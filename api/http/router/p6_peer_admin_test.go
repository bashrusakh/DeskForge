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

type p6RouterLifecycle struct {
	statusResult service.PeerMutationResult
	statusErr    error
	statusCalls  []string
	deleteCalls  []string
	getResults   map[string]*service.PeerRegistration
}

func (f *p6RouterLifecycle) PeerStatus(guid string, disabled bool) (service.PeerMutationResult, error) {
	f.statusCalls = append(f.statusCalls, guid)
	if f.statusErr != nil {
		return "", f.statusErr
	}
	return f.statusResult, nil
}

func (f *p6RouterLifecycle) PeerDelete(guid string) (service.PeerMutationResult, error) {
	f.deleteCalls = append(f.deleteCalls, guid)
	return service.PeerMutationApplied, nil
}

func (f *p6RouterLifecycle) PeerGetByGuid(guid string) (*service.PeerRegistration, error) {
	if registration, ok := f.getResults[guid]; ok {
		found := *registration
		return &found, nil
	}
	return nil, service.ErrPeerNotFound
}

type p6RouterLookup struct {
	registrations map[string]service.PeerRegistration
}

func (f *p6RouterLookup) GetRegistrationById(id string) (*service.PeerRegistration, error) {
	registration, ok := f.registrations[id]
	if !ok {
		return nil, service.ErrPeerNotFound
	}
	return &registration, nil
}

func p6RouterPeer(t *testing.T, h *p4Harness, id string, seed byte, orgID, userID, groupID uint) *model.Peer {
	t.Helper()
	guid := fmt.Sprintf("%032x", seed)
	peer := &model.Peer{
		Id: id, Uuid: "p6-uuid-" + id, Guid: &guid, OrganizationId: orgID,
		UserId: userID, GroupId: groupID, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateNone,
	}
	if userID > 0 {
		peer.AssignmentState = model.PeerAssignmentStateVerified
	}
	if err := h.db.Create(peer).Error; err != nil {
		t.Fatalf("create router peer %s: %v", id, err)
	}
	return peer
}

func p6PeerListIDs(t *testing.T, raw orgEnvelope) map[string]bool {
	t.Helper()
	var page struct {
		List []struct {
			Id string `json:"id"`
		} `json:"list"`
	}
	if err := json.Unmarshal(raw.Data, &page); err != nil {
		t.Fatalf("decode peer list: %v (%s)", err, string(raw.Data))
	}
	ids := map[string]bool{}
	for _, row := range page.List {
		ids[row.Id] = true
	}
	return ids
}

func p6PeerAudits(t *testing.T, h *p4Harness) int64 {
	t.Helper()
	var count int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func p6PeerMustOK(t *testing.T, h *p4Harness, actor, method, path, body string) orgEnvelope {
	t.Helper()
	status, env, raw := h.adminCall(actor, method, path, body)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("%s %s as %s = %d code=%d raw=%s", method, path, actor, status, env.Code, raw)
	}
	return env
}

func TestP6PeerAdminScopeAndRoleMatrix(t *testing.T) {
	h := newP4Harness(t, true)
	peerA := p6RouterPeer(t, h, "p6-router-a", 0xA1, h.orgA.Id, 0, 0)
	peerA2 := p6RouterPeer(t, h, "p6-router-a2", 0xA2, h.orgA.Id, 0, 0)
	peerB := p6RouterPeer(t, h, "p6-router-b", 0xB1, h.orgB.Id, 0, 0)
	p6RouterPeer(t, h, "p6-router-0", 0xB2, 0, 0, 0)
	fake := &p6RouterLifecycle{statusResult: service.PeerMutationApplied, getResults: map[string]*service.PeerRegistration{}}
	service.AllService.PeerService.Lifecycle = fake
	service.AllService.PeerService.ClaimLookup = &p6RouterLookup{registrations: map[string]service.PeerRegistration{}}

	// List: org_admin sees only its own org; org_id injection is ignored;
	// global staff keep the legacy GlobalScope; member/org_member is denied.
	status, env, raw := h.adminCall("org-admin-a", http.MethodGet, "/api/admin/peer/list?page=1&page_size=100", "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org admin list = %d code=%d raw=%s", status, env.Code, raw)
	}
	ids := p6PeerListIDs(t, env)
	if !ids["p6-router-a"] || !ids["p6-router-a2"] || !ids["p4-peer-a"] {
		t.Fatalf("org admin list missing own peers: %v", ids)
	}
	for _, leaked := range []string{"p6-router-b", "p6-router-0", "p4-peer-b"} {
		if ids[leaked] {
			t.Fatalf("org admin list leaked %s: %v", leaked, ids)
		}
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodGet,
		"/api/admin/peer/list?page=1&page_size=100&org_id="+fmt.Sprint(h.orgB.Id), "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org admin injected list = %d code=%d raw=%s", status, env.Code, raw)
	}
	if ids = p6PeerListIDs(t, env); ids["p6-router-b"] || !ids["p6-router-a"] {
		t.Fatalf("org admin injected list = %v, want own org only", ids)
	}
	env = p6PeerMustOK(t, h, "global-admin", http.MethodGet, "/api/admin/peer/list?page=1&page_size=100", "")
	ids = p6PeerListIDs(t, env)
	if !ids["p6-router-a"] || !ids["p6-router-b"] || !ids["p6-router-0"] {
		t.Fatalf("global admin list = %v, want legacy all rows", ids)
	}
	for _, actor := range []string{"member-a", "org-admin-b"} {
		path := "/api/admin/peer/list?page=1&page_size=100"
		if actor == "org-admin-b" {
			// org_admin_b is allowed its own org; verify it sees B only.
			env = p6PeerMustOK(t, h, actor, http.MethodGet, path, "")
			ids = p6PeerListIDs(t, env)
			if !ids["p6-router-b"] || ids["p6-router-a"] || ids["p6-router-0"] {
				t.Fatalf("org admin B list = %v", ids)
			}
			continue
		}
		status, env, raw = h.adminCall(actor, http.MethodGet, path, "")
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("%s list = %d code=%d raw=%s, want 403", actor, status, env.Code, raw)
		}
	}
	status, env, raw = h.request("", http.MethodGet, "/api/admin/peer/list", "", nil)
	if status == http.StatusOK && env.Code == 0 {
		t.Fatalf("anonymous list = %d code=%d raw=%s, want auth denial", status, env.Code, raw)
	}
	if strings.Contains(raw, "p6-router-a") {
		t.Fatalf("anonymous list leaked peer: %s", raw)
	}

	// Detail: foreign and missing rows are indistinguishable.
	p6PeerMustOK(t, h, "org-admin-a", http.MethodGet, "/api/admin/peer/detail/"+fmt.Sprint(peerA.RowId), "")
	for _, id := range []uint{peerB.RowId, 999999} {
		status, env, raw = h.adminCall("org-admin-a", http.MethodGet,
			"/api/admin/peer/detail/"+fmt.Sprint(id), "")
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("foreign/missing detail %d = %d code=%d msg=%q raw=%s", id, status, env.Code, env.Message, raw)
		}
	}

	// Update: own row allowed and audited to its org; foreign/missing share the
	// same envelope and leave the foreign row unchanged.
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost, "/api/admin/peer/update",
		fmt.Sprintf(`{"row_id":%d,"hostname":"own-host","organization_id":%d,"org_id":%d}`, peerA.RowId, h.orgB.Id, h.orgB.Id))
	_ = env
	if saved := loadRouterPeer(t, h, peerA.RowId); saved.Hostname != "own-host" || saved.OrganizationId != h.orgA.Id {
		t.Fatalf("own update = %+v", saved)
	}
	var foreignUpdateBody string
	for _, id := range []uint{peerB.RowId, 999999} {
		status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/peer/update",
			fmt.Sprintf(`{"row_id":%d,"hostname":"forbidden"}`, id))
		if status != http.StatusOK || env.Code == 0 {
			t.Fatalf("foreign/missing update %d = %d code=%d raw=%s, want rejection", id, status, env.Code, raw)
		}
		if id == peerB.RowId {
			foreignUpdateBody = raw
		} else if raw != foreignUpdateBody {
			t.Fatalf("foreign/missing update bodies differ:\nforeign=%s\nmissing=%s", foreignUpdateBody, raw)
		}
	}
	if saved := loadRouterPeer(t, h, peerB.RowId); saved.Hostname != "" {
		t.Fatalf("foreign update changed peer: %+v", saved)
	}

	// Assign: org_admin assigns within its org; foreign peer and foreign user
	// are rejected without changing the peer.
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost, "/api/admin/peer/assign",
		fmt.Sprintf(`{"row_id":%d,"user_id":%d,"group_id":%d}`, peerA.RowId, h.memberA.Id, h.deviceGroupA.Id))
	if saved := loadRouterPeer(t, h, peerA.RowId); saved.UserId != h.memberA.Id || saved.GroupId != h.deviceGroupA.Id ||
		saved.OrganizationId != h.orgA.Id {
		t.Fatalf("own assign = %+v", saved)
	}
	auditRows := h.auditRows(h.orgA.Id, model.ServerAuditActionPeerAssign)
	if len(auditRows) != 1 || auditRows[0].OrganizationId != h.orgA.Id {
		t.Fatalf("assign audit = %+v", auditRows)
	}
	for _, body := range []string{
		fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peerB.RowId, h.memberA.Id),
		fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peerA2.RowId, h.memberB.Id),
	} {
		status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/peer/assign", body)
		if status != http.StatusOK || env.Code != 101 {
			t.Fatalf("bounded assign %s = %d code=%d raw=%s", body, status, env.Code, raw)
		}
	}
	if saved := loadRouterPeer(t, h, peerB.RowId); saved.UserId != 0 {
		t.Fatalf("foreign assign changed peer: %+v", saved)
	}
	if saved := loadRouterPeer(t, h, peerA2.RowId); saved.UserId != 0 {
		t.Fatalf("foreign user assign changed peer: %+v", saved)
	}

	// Status and delete: own org allowed through fake HBBS; foreign row is
	// rejected before any HBBS command.
	fake.getResults[*peerA.Guid] = &service.PeerRegistration{
		Guid: *peerA.Guid, Id: peerA.Id, Uuid: strings.TrimPrefix(peerA.Uuid, "p6-uuid-"), Status: 1,
	}
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost, "/api/admin/peer/status",
		fmt.Sprintf(`{"row_id":%d,"status":1}`, peerA.RowId))
	if saved := loadRouterPeer(t, h, peerA.RowId); saved.HbbsStatus == nil || *saved.HbbsStatus != 1 {
		t.Fatalf("own status = %+v", saved)
	}
	statusCalls := len(fake.statusCalls)
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/peer/status",
		fmt.Sprintf(`{"row_id":%d,"status":1}`, peerB.RowId))
	if status != http.StatusOK || env.Code != 101 || len(fake.statusCalls) != statusCalls {
		t.Fatalf("foreign status = %d code=%d calls=%d raw=%s", status, env.Code, len(fake.statusCalls), raw)
	}

	delA := p6RouterPeer(t, h, "p6-router-del-a", 0xC1, h.orgA.Id, h.memberA.Id, 0)
	delB := p6RouterPeer(t, h, "p6-router-del-b", 0xC2, h.orgB.Id, h.memberB.Id, 0)
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost, "/api/admin/peer/delete",
		fmt.Sprintf(`{"row_id":%d}`, delA.RowId))
	if saved := loadRouterPeer(t, h, delA.RowId); saved.MatchState != model.PeerMatchStateRegistrationGone ||
		saved.OrganizationId != h.orgA.Id {
		t.Fatalf("own delete = %+v", saved)
	}
	deleteCalls := len(fake.deleteCalls)
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/peer/delete",
		fmt.Sprintf(`{"row_id":%d}`, delB.RowId))
	if status != http.StatusOK || env.Code != 101 || len(fake.deleteCalls) != deleteCalls {
		t.Fatalf("foreign delete = %d code=%d calls=%d raw=%s", status, env.Code, len(fake.deleteCalls), raw)
	}
	if saved := loadRouterPeer(t, h, delB.RowId); saved.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("foreign delete changed row: %+v", saved)
	}

	// BatchDelete: flag-on mixed/foreign/missing rejects the whole batch before
	// any HBBS call; a valid own batch keeps the per-row outcome shape.
	batchA1 := p6RouterPeer(t, h, "p6-router-batch-a1", 0xD1, h.orgA.Id, 0, 0)
	batchA2 := p6RouterPeer(t, h, "p6-router-batch-a2", 0xD2, h.orgA.Id, 0, 0)
	batchB := p6RouterPeer(t, h, "p6-router-batch-b", 0xD3, h.orgB.Id, 0, 0)
	callsBefore := len(fake.deleteCalls)
	for _, body := range []string{
		fmt.Sprintf(`{"row_ids":[%d,%d]}`, batchA1.RowId, batchB.RowId),
		fmt.Sprintf(`{"row_ids":[%d,999999]}`, batchA1.RowId),
	} {
		status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/peer/batchDelete", body)
		if status != http.StatusOK || env.Code != 101 || len(fake.deleteCalls) != callsBefore {
			t.Fatalf("invalid batch %s = %d code=%d calls=%d raw=%s", body, status, env.Code, len(fake.deleteCalls), raw)
		}
	}
	if loadRouterPeer(t, h, batchA1.RowId).MatchState != model.PeerMatchStateMatched ||
		loadRouterPeer(t, h, batchB.RowId).MatchState != model.PeerMatchStateMatched {
		t.Fatal("invalid batch changed rows")
	}
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost, "/api/admin/peer/batchDelete",
		fmt.Sprintf(`{"row_ids":[%d,%d]}`, batchA1.RowId, batchA2.RowId))
	var outcomes []service.PeerDeleteOutcome
	if err := json.Unmarshal(env.Data, &outcomes); err != nil || len(outcomes) != 2 {
		t.Fatalf("valid batch outcomes = %s err=%v", string(env.Data), err)
	}
	for _, outcome := range outcomes {
		if outcome.Result != service.PeerDeleteResultDeleted {
			t.Fatalf("valid batch outcome = %+v", outcome)
		}
	}

	// Create/import remain global staff only and ignore injected organization
	// fields; a new row is unassigned (organization_id = 0).
	lookup := service.AllService.PeerService.ClaimLookup.(*p6RouterLookup)
	lookup.registrations["p6-router-import"] = service.PeerRegistration{
		Guid: fmt.Sprintf("%032x", 0xE1), Id: "p6-router-import", Uuid: strings.Repeat("ab", 16),
	}
	for _, actor := range []string{"org-admin-a", "member-a"} {
		for _, path := range []string{"/api/admin/peer/create", "/api/admin/peer/import"} {
			status, env, raw = h.adminCall(actor, http.MethodPost, path, `{"id":"p6-router-import"}`)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("%s %s = %d code=%d raw=%s, want 403", actor, path, status, env.Code, raw)
			}
		}
	}
	env = p6PeerMustOK(t, h, "global-admin", http.MethodPost, "/api/admin/peer/create",
		fmt.Sprintf(`{"id":"p6-router-import","alias":"imported","organization_id":%d,"org_id":%d}`, h.orgB.Id, h.orgB.Id))
	var imported model.Peer
	if err := h.db.Where("id = ?", "p6-router-import").First(&imported).Error; err != nil {
		t.Fatalf("load imported peer: %v", err)
	}
	if imported.OrganizationId != 0 || imported.Alias != "imported" {
		t.Fatalf("imported peer = %+v, want unassigned", imported)
	}
}

func loadRouterPeer(t *testing.T, h *p4Harness, rowID uint) model.Peer {
	t.Helper()
	var peer model.Peer
	if err := h.db.Where("row_id = ?", rowID).First(&peer).Error; err != nil {
		t.Fatalf("load peer %d: %v", rowID, err)
	}
	return peer
}

func TestP6PeerAdminExpiredLicenseAssign(t *testing.T) {
	h := newP4Harness(t, true)
	peer := p6RouterPeer(t, h, "p6-expired-a", 0xF1, h.orgA.Id, 0, 0)
	now := time.Now().UTC()
	applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
		Version:       service.LicenseArtifactVersion,
		LicenseId:     "p6-expired-license",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "p6-expired"},
		Features:      model.LicenseFeatureIDs(),
		IssuedAt:      now.Add(-60 * 24 * time.Hour).Unix(),
		NotBefore:     now.Add(-60 * 24 * time.Hour).Unix(),
		ExpiresAt:     now.Add(-30 * 24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	})
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	auditsBefore := p6PeerAudits(t, h)
	status, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/peer/assign",
		fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, h.memberA.Id))
	if status != http.StatusOK || env.Code != 402 || env.Message != "license expired" {
		t.Fatalf("expired assign = %d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	saved := loadRouterPeer(t, h, peer.RowId)
	if saved.UserId != 0 || saved.GroupId != 0 || saved.OrganizationId != h.orgA.Id {
		t.Fatalf("expired assign changed peer: %+v", saved)
	}
	if p6PeerAudits(t, h) != auditsBefore {
		t.Fatal("expired assign wrote audit rows")
	}
}

func TestP6PeerAdminFlagOffGuardUnchanged(t *testing.T) {
	h := newP4Harness(t, false)
	status, env, raw := h.adminCall("global-admin", http.MethodGet, "/api/admin/peer/list?page=1&page_size=100", "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag-off global admin list = %d code=%d raw=%s", status, env.Code, raw)
	}
	for _, path := range []string{"/api/admin/peer/list", "/api/admin/peer/create", "/api/admin/peer/import"} {
		method := http.MethodGet
		if strings.HasSuffix(path, "create") || strings.HasSuffix(path, "import") {
			method = http.MethodPost
		}
		status, env, raw = h.adminCall("org-admin-a", method, path, `{"id":"p6-off"}`)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("flag-off org admin %s = %d code=%d raw=%s, want legacy 403", path, status, env.Code, raw)
		}
	}
	status, env, raw = h.adminCall("member-a", http.MethodPost, "/api/admin/peer/simpleData", `{"ids":["missing"]}`)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag-off member simpleData = %d code=%d raw=%s, want legacy allow", status, env.Code, raw)
	}
}
