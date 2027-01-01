package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func s5AddActor(t *testing.T, h *p4Harness, username string, role model.Role, orgID uint, orgRole string) string {
	t.Helper()
	u := h.createUser(username, role, orgID, orgRole, model.COMMON_STATUS_ENABLE)
	token := h.newToken(u)
	h.tokens[username] = token
	return token
}

func s5EnsureAuditTables(t *testing.T, h *p4Harness) {
	t.Helper()
	if err := h.db.AutoMigrate(&model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate audit tables: %v", err)
	}
}

func s5NewPeer(t *testing.T, h *p4Harness, id string, orgID uint, seq int) *model.Peer {
	t.Helper()
	guid := fmt.Sprintf("%032x", 0x7000+seq)
	peer := &model.Peer{
		Id: id, Uuid: "s5-uuid-" + id, Guid: &guid, OrganizationId: orgID,
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateNone,
	}
	if err := h.db.Create(peer).Error; err != nil {
		t.Fatalf("create s5 peer %s: %v", id, err)
	}
	return peer
}

func s5WithOrgQuery(path, value string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "org_id=" + value
}

func s5OrgAdmin(h *p4Harness, orgID uint) *model.User {
	if orgID == h.orgA.Id {
		return h.orgAdminA
	}
	return h.orgAdminB
}

func s5OrgMember(h *p4Harness, orgID uint) *model.User {
	if orgID == h.orgA.Id {
		return h.memberA
	}
	return h.memberB
}

func s5PeerDetailRow(h *p4Harness, orgID uint) uint {
	if orgID == h.orgA.Id {
		return h.peerA.RowId
	}
	return h.peerB.RowId
}

func s5DeviceGroupID(h *p4Harness, orgID uint) uint {
	if orgID == h.orgA.Id {
		return h.deviceGroupA.Id
	}
	return h.deviceGroupB.Id
}

type s5GuardRoute struct {
	name    string
	method  string
	request func(t *testing.T, h *p4Harness, orgID uint, seq int) (string, string)
}

func s5GuardRoutes() []s5GuardRoute {
	return []s5GuardRoute{
		{"users/detail", http.MethodGet, func(t *testing.T, h *p4Harness, orgID uint, _ int) (string, string) {
			return fmt.Sprintf("/api/admin/org/users/detail/%d", s5OrgAdmin(h, orgID).Id), ""
		}},
		{"group/list", http.MethodGet, func(_ *testing.T, _ *p4Harness, _ uint, _ int) (string, string) {
			return "/api/admin/org/group/list?page=1&page_size=100&sort_by=name", ""
		}},
		{"peer/list", http.MethodGet, func(_ *testing.T, _ *p4Harness, _ uint, _ int) (string, string) {
			return "/api/admin/org/peer/list?page=1&page_size=100", ""
		}},
		{"peer/detail", http.MethodGet, func(_ *testing.T, h *p4Harness, orgID uint, _ int) (string, string) {
			return fmt.Sprintf("/api/admin/org/peer/detail/%d", s5PeerDetailRow(h, orgID)), ""
		}},
		{"peer/status", http.MethodPost, func(t *testing.T, h *p4Harness, orgID uint, seq int) (string, string) {
			peer := s5NewPeer(t, h, fmt.Sprintf("s5-status-%d", seq), orgID, seq)
			fake := service.AllService.PeerService.Lifecycle.(*p6RouterLifecycle)
			fake.getResults[*peer.Guid] = &service.PeerRegistration{
				Guid: *peer.Guid, Id: peer.Id, Uuid: peer.Uuid, Status: 1,
			}
			return "/api/admin/org/peer/status", fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId)
		}},
		{"peer/assign", http.MethodPost, func(t *testing.T, h *p4Harness, orgID uint, seq int) (string, string) {
			peer := s5NewPeer(t, h, fmt.Sprintf("s5-assign-%d", seq), orgID, seq)
			return "/api/admin/org/peer/assign",
				fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, s5OrgMember(h, orgID).Id)
		}},
		{"peer/delete", http.MethodPost, func(t *testing.T, h *p4Harness, orgID uint, seq int) (string, string) {
			peer := s5NewPeer(t, h, fmt.Sprintf("s5-delete-%d", seq), orgID, seq)
			return "/api/admin/org/peer/delete", fmt.Sprintf(`{"row_id":%d}`, peer.RowId)
		}},
		{"device_group/list", http.MethodGet, func(_ *testing.T, _ *p4Harness, _ uint, _ int) (string, string) {
			return "/api/admin/org/device_group/list?page=1&page_size=100&sort_by=name", ""
		}},
		{"device_group/detail", http.MethodGet, func(_ *testing.T, h *p4Harness, orgID uint, _ int) (string, string) {
			return fmt.Sprintf("/api/admin/org/device_group/detail/%d", s5DeviceGroupID(h, orgID)), ""
		}},
		{"device_group/create", http.MethodPost, func(_ *testing.T, _ *p4Harness, _ uint, seq int) (string, string) {
			return "/api/admin/org/device_group/create", fmt.Sprintf(`{"name":"s5-guard-create-%d"}`, seq)
		}},
		{"device_group/update", http.MethodPost, func(t *testing.T, h *p4Harness, orgID uint, seq int) (string, string) {
			group := &model.DeviceGroup{OrganizationId: orgID, Name: fmt.Sprintf("s5-guard-update-%d", seq)}
			if err := h.db.Create(group).Error; err != nil {
				t.Fatal(err)
			}
			return "/api/admin/org/device_group/update",
				fmt.Sprintf(`{"id":%d,"name":"s5-guard-updated-%d"}`, group.Id, seq)
		}},
		{"device_group/delete", http.MethodPost, func(t *testing.T, h *p4Harness, orgID uint, seq int) (string, string) {
			group := &model.DeviceGroup{OrganizationId: orgID, Name: fmt.Sprintf("s5-guard-delete-%d", seq)}
			if err := h.db.Create(group).Error; err != nil {
				t.Fatal(err)
			}
			return "/api/admin/org/device_group/delete", fmt.Sprintf(`{"id":%d}`, group.Id)
		}},
		{"login_log/list", http.MethodGet, func(_ *testing.T, _ *p4Harness, _ uint, _ int) (string, string) {
			return "/api/admin/org/login_log/list?page=1&page_size=100", ""
		}},
		{"audit_conn/list", http.MethodGet, func(_ *testing.T, _ *p4Harness, _ uint, _ int) (string, string) {
			return "/api/admin/org/audit_conn/list?page=1&page_size=100", ""
		}},
		{"audit_file/list", http.MethodGet, func(_ *testing.T, _ *p4Harness, _ uint, _ int) (string, string) {
			return "/api/admin/org/audit_file/list?page=1&page_size=100", ""
		}},
		{"server_audit/list", http.MethodGet, func(_ *testing.T, _ *p4Harness, _ uint, _ int) (string, string) {
			return "/api/admin/org/server_audit/list?page=1&page_size=100", ""
		}},
	}
}

func TestOrgPortalStage5OrgGuardMatrixAllNewRoutes(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	s5AddActor(t, h, "operator", model.RoleOperator, 0, "")
	s5AddActor(t, h, "auditor", model.RoleAuditor, 0, "")
	s5AddActor(t, h, "org-operator-a", model.RoleSelfService, h.orgA.Id, model.OrgRoleOperator)
	s5AddActor(t, h, "org-auditor-a", model.RoleSelfService, h.orgA.Id, model.OrgRoleAuditor)
	s5AddActor(t, h, "disabled-org-admin", model.RoleSelfService, h.orgDisabled.Id, model.OrgRoleAdmin)
	s5AddActor(t, h, "unscoped", model.RoleSelfService, 0, "")
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake

	seq := 0
	next := func() int {
		seq++
		return seq
	}
	deniedActors := []struct {
		name  string
		token string
	}{
		{"org_member", h.tokens["member-a"]},
		{"operator", h.tokens["operator"]},
		{"auditor", h.tokens["auditor"]},
		{"unscoped", h.tokens["unscoped"]},
		{"disabled org admin", h.tokens["disabled-org-admin"]},
		{"anonymous", ""},
	}
	for _, route := range s5GuardRoutes() {
		route := route
		t.Run(route.name, func(t *testing.T) {
			basePath, baseBody := route.request(t, h, h.orgA.Id, next())

			for _, actor := range deniedActors {
				status, env, raw := h.request(actor.token, route.method, basePath, baseBody, nil)
				if status != http.StatusOK || env.Code != 403 {
					t.Fatalf("denied %s %s %s status=%d code=%d raw=%s, want 403",
						actor.name, route.method, route.name, status, env.Code, raw)
				}
			}
			for _, suffix := range []string{
				"", "org_id=0", "org_id=abc", "org_id=999999",
				fmt.Sprintf("org_id=%d", h.orgDisabled.Id),
			} {
				path := basePath
				if suffix != "" {
					path = s5WithOrgQuery(basePath, strings.TrimPrefix(suffix, "org_id="))
				}
				status, env, raw := h.request(h.tokens["global-admin"], route.method, path, baseBody, nil)
				if status != http.StatusOK || env.Code != 403 {
					t.Fatalf("global admin bad selection %q %s %s status=%d code=%d raw=%s, want 403",
						suffix, route.method, route.name, status, env.Code, raw)
				}
			}

			path, body := route.request(t, h, h.orgA.Id, next())
			status, env, raw := h.request(h.tokens["org-admin-a"], route.method,
				s5WithOrgQuery(path, fmt.Sprint(h.orgB.Id)), body,
				map[string]string{"org_id": fmt.Sprint(h.orgB.Id), "X-Organization-Id": fmt.Sprint(h.orgB.Id)})
			if status != http.StatusOK || env.Code != 0 {
				t.Fatalf("org admin ignored query %s %s status=%d code=%d raw=%s",
					route.method, route.name, status, env.Code, raw)
			}

			for _, orgID := range []uint{h.orgA.Id, h.orgB.Id} {
				path, body = route.request(t, h, orgID, next())
				status, env, raw := h.request(h.tokens["global-admin"], route.method,
					s5WithOrgQuery(path, fmt.Sprint(orgID)), body, nil)
				if status != http.StatusOK || env.Code != 0 {
					t.Fatalf("global admin selected %d %s %s status=%d code=%d raw=%s",
						orgID, route.method, route.name, status, env.Code, raw)
				}
			}
		})
	}
}

func TestOrgPortalStage5NonOpenedSurfacesAndLegacyRoutes(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	zeroPeer := s5NewPeer(t, h, "s5-legacy-zero-peer", 0, 1)

	deniedRoutes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/admin/group/list", ""},
		{http.MethodGet, "/api/admin/group/detail/1", ""},
		{http.MethodPost, "/api/admin/group/create", `{"name":"nope"}`},
		{http.MethodPost, "/api/admin/group/update", `{"id":1,"name":"nope"}`},
		{http.MethodPost, "/api/admin/group/delete", `{"id":1}`},
		{http.MethodGet, "/api/admin/address_book/list", ""},
		{http.MethodPost, "/api/admin/address_book/create", `{"id":"x"}`},
		{http.MethodPost, "/api/admin/address_book/update", `{"id":"x"}`},
		{http.MethodPost, "/api/admin/address_book/delete", `{"id":"x"}`},
		{http.MethodPost, "/api/admin/address_book/batchCreate", `{"peers":[]}`},
		{http.MethodPost, "/api/admin/address_book/batchCreateFromPeers", `{"ids":[]}`},
		{http.MethodGet, "/api/admin/address_book_collection/list", ""},
		{http.MethodPost, "/api/admin/address_book_collection/create", `{"name":"nope"}`},
		{http.MethodGet, "/api/admin/address_book_collection_rule/list", ""},
		{http.MethodPost, "/api/admin/address_book_collection_rule/create", `{}`},
		{http.MethodGet, "/api/admin/tag/list", ""},
		{http.MethodGet, "/api/admin/tag/detail/1", ""},
		{http.MethodPost, "/api/admin/tag/create", `{"name":"nope"}`},
		{http.MethodPost, "/api/admin/tag/update", `{"id":1,"name":"nope"}`},
		{http.MethodPost, "/api/admin/tag/delete", `{"id":1}`},
		{http.MethodGet, "/api/admin/share_record/list", ""},
		{http.MethodPost, "/api/admin/share_record/delete", `{"id":1}`},
		{http.MethodPost, "/api/admin/share_record/batchDelete", `{"ids":[1]}`},
		{http.MethodGet, "/api/admin/user_token/list", ""},
		{http.MethodPost, "/api/admin/user_token/delete", `{"id":1}`},
		{http.MethodPost, "/api/admin/user_token/batchDelete", `{"ids":[1]}`},
		{http.MethodGet, "/api/admin/access/policy", ""},
		{http.MethodGet, "/api/admin/access/report", ""},
		{http.MethodGet, "/api/admin/access/user_group_rule/list", ""},
		{http.MethodGet, "/api/admin/access/device_group_grant/list", ""},
		{http.MethodPost, "/api/admin/access/policy", `{}`},
		{http.MethodPost, "/api/admin/access/policy/reset", `{}`},
		{http.MethodPost, "/api/admin/access/user_group_rule/create", `{}`},
		{http.MethodPost, "/api/admin/access/user_group_rule/delete", `{"id":1}`},
		{http.MethodPost, "/api/admin/access/device_group_grant/create", `{}`},
		{http.MethodPost, "/api/admin/access/device_group_grant/delete", `{"id":1}`},
		{http.MethodGet, "/api/admin/organization/list", ""},
		{http.MethodGet, "/api/admin/organization/detail/1", ""},
		{http.MethodPost, "/api/admin/organization/create", `{"name":"nope"}`},
		{http.MethodPost, "/api/admin/organization/update", `{"id":1,"name":"nope"}`},
		{http.MethodPost, "/api/admin/organization/disable", `{"id":1}`},
		{http.MethodPost, "/api/admin/organization/delete", `{"id":1}`},
		{http.MethodGet, "/api/admin/license/status", ""},
		{http.MethodPost, "/api/admin/license/import", `{}`},
		{http.MethodPost, "/api/admin/license/profile", `{}`},
		{http.MethodPost, "/api/admin/license/revoke", `{}`},
		{http.MethodPost, "/api/admin/license/reset-clock", `{}`},
		{http.MethodGet, "/api/admin/backup", ""},
		{http.MethodPost, "/api/admin/backup", `{}`},
		{http.MethodGet, "/api/admin/user/list", ""},
		{http.MethodPost, "/api/admin/user/create", `{"username":"nope"}`},
	}
	for _, tc := range deniedRoutes {
		for _, token := range []string{h.tokens["org-admin-a"], h.tokens["member-a"], h.tokens["org-operator-a"], h.tokens["org-auditor-a"]} {
			status, env, raw := h.request(token, tc.method, tc.path, tc.body, nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("non-opened route %s %s status=%d code=%d raw=%s, want 403",
					tc.method, tc.path, status, env.Code, raw)
			}
		}
	}
	if status, env, raw := h.adminCall("global-admin", http.MethodGet, "/api/admin/group/list", ""); status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global group list changed status=%d code=%d raw=%s", status, env.Code, raw)
	}

	legacyPeers := p6PeerMustOK(t, h, "global-admin", http.MethodGet,
		fmt.Sprintf("/api/admin/peer/list?org_id=%d&page=1&page_size=100", h.orgA.Id), "")
	peerIDs := p6PeerListIDs(t, legacyPeers)
	for _, id := range []string{h.peerA.Id, h.peerB.Id, zeroPeer.Id} {
		if !peerIDs[id] {
			t.Fatalf("legacy global admin peer list with org_id missing %s: %v", id, peerIDs)
		}
	}

	tokenA := p6bRouterToken(t, h, h.orgA.Id, "s5-token-a")
	tokenB := p6bRouterToken(t, h, h.orgB.Id, "s5-token-b")
	tokenZero := p6bRouterToken(t, h, 0, "s5-token-zero")
	orgAdminTokens := func(env orgEnvelope) map[uint]bool {
		return p6bDeviceTokenIDs(t, env)
	}
	ownTokens := orgAdminTokens(p6PeerMustOK(t, h, "org-admin-a", http.MethodGet,
		fmt.Sprintf("/api/admin/device_token/list?page=1&page_size=100&org_id=%d", h.orgB.Id), ""))
	if !ownTokens[tokenA.Id] || ownTokens[tokenB.Id] || ownTokens[tokenZero.Id] {
		t.Fatalf("legacy org admin device token list = %v", ownTokens)
	}
	for _, actor := range []string{"member-a", "org-operator-a", "org-auditor-a"} {
		if status, env, raw := h.adminCall(actor, http.MethodGet, "/api/admin/device_token/list", ""); status != http.StatusOK || env.Code != 403 {
			t.Fatalf("legacy %s device token list status=%d code=%d raw=%s, want 403", actor, status, env.Code, raw)
		}
	}
	globalTokens := orgAdminTokens(p6PeerMustOK(t, h, "global-admin", http.MethodGet,
		"/api/admin/device_token/list?page=1&page_size=100", ""))
	for _, id := range []uint{tokenA.Id, tokenB.Id, tokenZero.Id} {
		if !globalTokens[id] {
			t.Fatalf("legacy global device token list missing %d: %v", id, globalTokens)
		}
	}
}

func TestOrgPortalStage5MixedOrgBatchRegression(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake

	peerA1 := s5NewPeer(t, h, "s5-batch-a1", h.orgA.Id, 1)
	peerA2 := s5NewPeer(t, h, "s5-batch-a2", h.orgA.Id, 2)
	peerB := s5NewPeer(t, h, "s5-batch-b", h.orgB.Id, 3)
	zeroPeer := s5NewPeer(t, h, "s5-batch-zero", 0, 4)
	rejectBodies := []string{
		fmt.Sprintf(`{"row_ids":[%d,%d]}`, peerA1.RowId, peerB.RowId),
		fmt.Sprintf(`{"row_ids":[%d]}`, peerB.RowId),
		fmt.Sprintf(`{"row_ids":[%d]}`, zeroPeer.RowId),
		fmt.Sprintf(`{"row_ids":[%d,999999]}`, peerA1.RowId),
	}
	for _, body := range rejectBodies {
		status, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/peer/batchDelete", body)
		if status != http.StatusOK || env.Code != 101 || len(fake.deleteCalls) != 0 {
			t.Fatalf("org admin invalid peer batch %s = %d code=%d calls=%d raw=%s",
				body, status, env.Code, len(fake.deleteCalls), raw)
		}
	}
	for _, peer := range []*model.Peer{peerA1, peerA2, peerB, zeroPeer} {
		if saved := loadRouterPeer(t, h, peer.RowId); saved.MatchState != model.PeerMatchStateMatched {
			t.Fatalf("rejected peer batch changed row %s: %+v", peer.Id, saved)
		}
	}
	env := p6PeerMustOK(t, h, "org-admin-a", http.MethodPost, "/api/admin/peer/batchDelete",
		fmt.Sprintf(`{"row_ids":[%d,%d]}`, peerA1.RowId, peerA2.RowId))
	var outcomes []service.PeerDeleteOutcome
	if err := json.Unmarshal(env.Data, &outcomes); err != nil || len(outcomes) != 2 {
		t.Fatalf("org admin valid peer batch = %s err=%v", string(env.Data), err)
	}
	if len(fake.deleteCalls) != 2 {
		t.Fatalf("org admin valid peer batch HBBS calls = %d, want 2", len(fake.deleteCalls))
	}

	globalA := s5NewPeer(t, h, "s5-batch-ga", h.orgA.Id, 5)
	globalB := s5NewPeer(t, h, "s5-batch-gb", h.orgB.Id, 6)
	globalZero := s5NewPeer(t, h, "s5-batch-gz", 0, 7)
	callsBefore := len(fake.deleteCalls)
	status, env, raw := h.adminCall("global-admin", http.MethodPost, "/api/admin/peer/batchDelete",
		fmt.Sprintf(`{"row_ids":[%d,999999]}`, globalA.RowId))
	if status != http.StatusOK || env.Code != 101 || len(fake.deleteCalls) != callsBefore ||
		loadRouterPeer(t, h, globalA.RowId).MatchState != model.PeerMatchStateMatched {
		t.Fatalf("global admin missing peer batch = %d code=%d calls=%d raw=%s",
			status, env.Code, len(fake.deleteCalls)-callsBefore, raw)
	}
	env = p6PeerMustOK(t, h, "global-admin", http.MethodPost, "/api/admin/peer/batchDelete",
		fmt.Sprintf(`{"row_ids":[%d,%d,%d]}`, globalA.RowId, globalB.RowId, globalZero.RowId))
	outcomes = nil
	if err := json.Unmarshal(env.Data, &outcomes); err != nil || len(outcomes) != 3 {
		t.Fatalf("global admin mixed peer batch = %s err=%v", string(env.Data), err)
	}
	if len(fake.deleteCalls)-callsBefore != 3 {
		t.Fatalf("global admin mixed peer batch HBBS calls = %d, want 3", len(fake.deleteCalls)-callsBefore)
	}

	// Legacy log batchDelete: deletion remains global-admin only, so org_admin
	// is rejected for every batch shape without changes. Global scope rejects a
	// missing id as a whole and deletes every existing id across organizations.
	for i, table := range orgPortalAuditTables {
		t.Run(table, func(t *testing.T) {
			a := orgPortalAuditSeed(t, h.orgHarness, table, "batch-a", h.orgA.Id, h.orgAdminA.Id, i*10+1)
			b := orgPortalAuditSeed(t, h.orgHarness, table, "batch-b", h.orgB.Id, h.orgAdminB.Id, i*10+2)
			zero := orgPortalAuditSeed(t, h.orgHarness, table, "batch-zero", 0, 0, i*10+3)
			path := "/api/admin/" + table + "/batchDelete"
			before := orgPortalAuditCount(t, h.orgHarness, table)
			for _, body := range []string{
				fmt.Sprintf(`{"ids":[%d,%d]}`, a, b),
				fmt.Sprintf(`{"ids":[%d]}`, b),
				fmt.Sprintf(`{"ids":[%d]}`, zero),
				fmt.Sprintf(`{"ids":[%d,999999]}`, a),
			} {
				status, env, raw := h.adminCall("org-admin-a", http.MethodPost, path, body)
				if status != http.StatusOK || env.Code != 403 {
					t.Fatalf("org admin legacy log batch %s = %d code=%d raw=%s, want 403", body, status, env.Code, raw)
				}
			}
			if orgPortalAuditCount(t, h.orgHarness, table) != before {
				t.Fatal("org admin rejected log batch changed rows")
			}
			status, env, raw = h.adminCall("global-admin", http.MethodPost, path, fmt.Sprintf(`{"ids":[%d,999999]}`, a))
			if status != http.StatusOK || env.Code != 101 || orgPortalAuditCount(t, h.orgHarness, table) != before {
				t.Fatalf("global admin missing log batch = %d code=%d raw=%s count=%d",
					status, env.Code, raw, orgPortalAuditCount(t, h.orgHarness, table))
			}
			status, env, raw = h.adminCall("global-admin", http.MethodPost, path,
				fmt.Sprintf(`{"ids":[%d,%d,%d]}`, a, b, zero))
			if status != http.StatusOK || env.Code != 0 || orgPortalAuditCount(t, h.orgHarness, table) != before-3 {
				t.Fatalf("global admin mixed log batch = %d code=%d raw=%s count=%d",
					status, env.Code, raw, orgPortalAuditCount(t, h.orgHarness, table))
			}
		})
	}
}

func TestOrgPortalStage5FlagOffLegacyPeerBatch(t *testing.T) {
	off := newP4Harness(t, false)
	offFake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = offFake
	offPeer := s5NewPeer(t, off, "s5-off-peer", off.orgA.Id, 8)
	status, env, raw := off.adminCall("global-admin", http.MethodPost, "/api/admin/peer/batchDelete",
		fmt.Sprintf(`{"row_ids":[%d,999999]}`, offPeer.RowId))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag off legacy peer batch = %d code=%d raw=%s", status, env.Code, raw)
	}
	var offOutcomes []service.PeerDeleteOutcome
	if err := json.Unmarshal(env.Data, &offOutcomes); err != nil || len(offOutcomes) != 2 ||
		offOutcomes[0].Result != service.PeerDeleteResultDeleted ||
		offOutcomes[1].Result != service.PeerDeleteResultNotFound {
		t.Fatalf("flag off legacy peer batch outcomes = %s err=%v", string(env.Data), err)
	}
	if saved := loadRouterPeer(t, off, offPeer.RowId); saved.MatchState != model.PeerMatchStateRegistrationGone {
		t.Fatalf("flag off legacy peer batch row = %+v", saved)
	}
}

func TestOrgPortalStage5FeaturePolicyProbes(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake

	expectedGroups := map[string][]string{
		model.LicenseFeatureAudit: {
			"/api/admin/org/audit_conn/*", "/api/admin/org/audit_file/*",
		},
		model.LicenseFeatureDeviceGroups: {
			"/api/admin/org/group/*", "/api/admin/org/device_group/*",
		},
	}
	for feature, groups := range expectedGroups {
		found := false
		for _, gate := range FeatureGatePolicy {
			if gate.Feature == feature {
				found = true
				for _, group := range groups {
					if !slices.Contains(gate.RouteGroups, group) {
						t.Fatalf("FeatureGatePolicy feature %s missing org route group %s: %v",
							feature, group, gate.RouteGroups)
					}
				}
			}
		}
		if !found {
			t.Fatalf("FeatureGatePolicy missing feature %s", feature)
		}
	}

	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	seq := 0
	next := func() int {
		seq++
		return seq
	}
	gatedProbes := func() []struct {
		name, method, path, body string
	} {
		createGroup := &model.DeviceGroup{OrganizationId: h.orgA.Id, Name: fmt.Sprintf("s5-feature-dg-%d", next())}
		if err := h.db.Create(createGroup).Error; err != nil {
			t.Fatal(err)
		}
		updateGroup := &model.DeviceGroup{OrganizationId: h.orgA.Id, Name: fmt.Sprintf("s5-feature-dg-up-%d", next())}
		if err := h.db.Create(updateGroup).Error; err != nil {
			t.Fatal(err)
		}
		deleteGroup := &model.DeviceGroup{OrganizationId: h.orgA.Id, Name: fmt.Sprintf("s5-feature-dg-del-%d", next())}
		if err := h.db.Create(deleteGroup).Error; err != nil {
			t.Fatal(err)
		}
		targetUser := func() *model.User {
			return h.createUser(fmt.Sprintf("s5-feature-user-%d", next()), model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		}
		upUser, statusUser, delUser, pwdUser := targetUser(), targetUser(), targetUser(), targetUser()
		return []struct{ name, method, path, body string }{
			{"group/list", http.MethodGet, "/api/admin/org/group/list", ""},
			{"device_group/list", http.MethodGet, "/api/admin/org/device_group/list", ""},
			{"device_group/detail", http.MethodGet, fmt.Sprintf("/api/admin/org/device_group/detail/%d", h.deviceGroupA.Id), ""},
			{"device_group/create", http.MethodPost, "/api/admin/org/device_group/create", fmt.Sprintf(`{"name":"s5-feature-create-%d"}`, next())},
			{"device_group/update", http.MethodPost, "/api/admin/org/device_group/update", fmt.Sprintf(`{"id":%d,"name":"s5-feature-updated"}`, updateGroup.Id)},
			{"device_group/delete", http.MethodPost, "/api/admin/org/device_group/delete", fmt.Sprintf(`{"id":%d}`, deleteGroup.Id)},
			{"users/create", http.MethodPost, "/api/admin/org/users/create", fmt.Sprintf(`{"username":"s5-feature-create-%d"}`, next())},
			{"users/update", http.MethodPost, "/api/admin/org/users/update", fmt.Sprintf(`{"id":%d,"nickname":"feature"}`, upUser.Id)},
			{"users/status", http.MethodPost, "/api/admin/org/users/status", fmt.Sprintf(`{"id":%d,"status":2}`, statusUser.Id)},
			{"users/delete", http.MethodPost, "/api/admin/org/users/delete", fmt.Sprintf(`{"id":%d}`, delUser.Id)},
			{"users/changePwd", http.MethodPost, "/api/admin/org/users/changePwd", fmt.Sprintf(`{"id":%d,"password":"feature-pass"}`, pwdUser.Id)},
			{"audit_conn/list", http.MethodGet, "/api/admin/org/audit_conn/list", ""},
			{"audit_file/list", http.MethodGet, "/api/admin/org/audit_file/list", ""},
		}
	}

	for _, probe := range gatedProbes() {
		status, env, raw := h.adminCall("org-admin-a", probe.method, probe.path, probe.body)
		if status != http.StatusOK || env.Code != 402 || env.Message != "feature not included in the current license" {
			t.Fatalf("free tier gated org probe %s status=%d code=%d msg=%q raw=%s",
				probe.name, status, env.Code, env.Message, raw)
		}
	}

	ungatedReads := []struct {
		name, path string
	}{
		{"current", "/api/admin/org/current"},
		{"license", "/api/admin/org/license"},
		{"dashboard", "/api/admin/org/dashboard"},
		{"users", "/api/admin/org/users"},
		{"users/detail", fmt.Sprintf("/api/admin/org/users/detail/%d", h.memberA.Id)},
		{"peer/list", "/api/admin/org/peer/list?page=1&page_size=100"},
		{"peer/detail", fmt.Sprintf("/api/admin/org/peer/detail/%d", h.peerA.RowId)},
		{"login_log/list", "/api/admin/org/login_log/list"},
		{"server_audit/list", "/api/admin/org/server_audit/list"},
	}
	for _, probe := range ungatedReads {
		status, env, raw := h.adminCall("org-admin-a", http.MethodGet, probe.path, "")
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("free tier ungated org probe %s status=%d code=%d msg=%q raw=%s",
				probe.name, status, env.Code, env.Message, raw)
		}
	}
	statusPeer := s5NewPeer(t, h, "s5-feature-status-peer", h.orgA.Id, next())
	fake.getResults[*statusPeer.Guid] = &service.PeerRegistration{
		Guid: *statusPeer.Guid, Id: statusPeer.Id, Uuid: statusPeer.Uuid, Status: 1,
	}
	assignPeer := s5NewPeer(t, h, "s5-feature-assign-peer", h.orgA.Id, next())
	deletePeer := s5NewPeer(t, h, "s5-feature-delete-peer", h.orgA.Id, next())
	ungatedActions := []struct {
		name, path, body string
	}{
		{"peer/status", "/api/admin/org/peer/status", fmt.Sprintf(`{"row_id":%d,"status":1}`, statusPeer.RowId)},
		{"peer/assign", "/api/admin/org/peer/assign", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, assignPeer.RowId, h.memberA.Id)},
		{"peer/delete", "/api/admin/org/peer/delete", fmt.Sprintf(`{"row_id":%d}`, deletePeer.RowId)},
	}
	for _, probe := range ungatedActions {
		status, env, raw := h.adminCall("org-admin-a", http.MethodPost, probe.path, probe.body)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("free tier ungated org action %s status=%d code=%d msg=%q raw=%s",
				probe.name, status, env.Code, env.Message, raw)
		}
	}

	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileOff, true); err != nil {
		t.Fatal(err)
	}
	for _, probe := range gatedProbes() {
		status, env, raw := h.adminCall("org-admin-a", probe.method, probe.path, probe.body)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("profile off org probe %s status=%d code=%d msg=%q raw=%s",
				probe.name, status, env.Code, env.Message, raw)
		}
	}
}

func TestOrgPortalStage5DashboardCountsIsolationAndParity(t *testing.T) {
	h := newP4Harness(t, true)
	h.createUser("s5-disabled-a", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
	h.createUser("s5-staff-in-a", model.RoleAdmin, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.createUser("s5-zero-member", model.RoleSelfService, 0, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	orgPortalCreateGroup(t, h.orgHarness, 0, "S5 Zero Group")
	h.addDeviceGroup(0, "S5 Zero Device Group")
	s5NewPeer(t, h, "s5-zero-peer", 0, 1)
	gonePeer := &model.Peer{
		Id: "s5-gone-a", Uuid: "s5-gone-a", OrganizationId: h.orgA.Id,
		MatchState: model.PeerMatchStateRegistrationGone,
	}
	quarantinePeer := &model.Peer{
		Id: "s5-quarantine-a", Uuid: "s5-quarantine-a", OrganizationId: h.orgA.Id,
		MatchState: model.PeerMatchStateQuarantined,
	}
	for _, peer := range []*model.Peer{gonePeer, quarantinePeer} {
		if err := h.db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
	}

	type dashboardView struct {
		OrganizationId    uint  `json:"organization_id"`
		TotalUsers        int64 `json:"total_users"`
		EnabledUsers      int64 `json:"enabled_users"`
		DisabledUsers     int64 `json:"disabled_users"`
		TotalGroups       int64 `json:"total_groups"`
		TotalDeviceGroups int64 `json:"total_device_groups"`
		TotalDevices      int64 `json:"total_devices"`
	}
	load := func(token, path string) dashboardView {
		t.Helper()
		status, env, raw := h.request(token, http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("GET %s status=%d code=%d raw=%s", path, status, env.Code, raw)
		}
		var view dashboardView
		if err := json.Unmarshal(env.Data, &view); err != nil {
			t.Fatalf("decode dashboard: %v", err)
		}
		return view
	}
	wantA := dashboardView{
		OrganizationId: h.orgA.Id, TotalUsers: 3, EnabledUsers: 2, DisabledUsers: 1,
		TotalGroups: 2, TotalDeviceGroups: 1, TotalDevices: 2,
	}
	wantB := dashboardView{
		OrganizationId: h.orgB.Id, TotalUsers: 2, EnabledUsers: 2, DisabledUsers: 0,
		TotalGroups: 2, TotalDeviceGroups: 1, TotalDevices: 1,
	}
	if got := load(h.tokens["org-admin-a"], "/api/admin/org/dashboard"); got != wantA {
		t.Fatalf("org A dashboard = %+v, want %+v", got, wantA)
	}
	if got := load(h.tokens["org-admin-b"], "/api/admin/org/dashboard"); got != wantB {
		t.Fatalf("org B dashboard = %+v, want %+v", got, wantB)
	}
	if got := load(h.tokens["global-admin"], s5WithOrgQuery("/api/admin/org/dashboard", fmt.Sprint(h.orgA.Id))); got != wantA {
		t.Fatalf("global admin selected A dashboard = %+v, want %+v", got, wantA)
	}
	if got := load(h.tokens["global-admin"], s5WithOrgQuery("/api/admin/org/dashboard", fmt.Sprint(h.orgB.Id))); got != wantB {
		t.Fatalf("global admin selected B dashboard = %+v, want %+v", got, wantB)
	}
}
