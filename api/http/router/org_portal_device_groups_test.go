package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type b3DeviceGroupRow struct {
	Id             uint   `json:"id"`
	OrganizationId uint   `json:"organization_id"`
	Name           string `json:"name"`
}

type b3DeviceGroupListView struct {
	List  []b3DeviceGroupRow `json:"list"`
	Total int64              `json:"total"`
}

func b3DecodeDeviceGroups(t *testing.T, env orgEnvelope) b3DeviceGroupListView {
	t.Helper()
	var view b3DeviceGroupListView
	if err := json.Unmarshal(env.Data, &view); err != nil {
		t.Fatalf("decode device groups: %v (%s)", err, string(env.Data))
	}
	return view
}

func b3DeviceGroupNames(view b3DeviceGroupListView) map[string]bool {
	names := make(map[string]bool, len(view.List))
	for _, row := range view.List {
		names[row.Name] = true
	}
	return names
}

func TestOrgPortalDeviceGroupsCRUDScopeAndGuards(t *testing.T) {
	h := newP4Harness(t, true)
	b3AddActor(t, h, "b3-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	b3AddActor(t, h, "b3-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
	b3AddActor(t, h, "b3-disabled-admin", model.RoleSelfService, h.orgDisabled.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	zeroGroup := h.addDeviceGroup(0, "B3 Zero Device Group")

	loadList := func(token, path string) b3DeviceGroupListView {
		t.Helper()
		status, env, raw := h.request(token, http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("GET %s status=%d code=%d msg=%q raw=%s", path, status, env.Code, env.Message, raw)
		}
		return b3DecodeDeviceGroups(t, env)
	}
	assertOwn := func(view b3DeviceGroupListView, orgID uint, wantName string) {
		t.Helper()
		names := b3DeviceGroupNames(view)
		if view.Total != 1 || len(view.List) != 1 || !names[wantName] || view.List[0].OrganizationId != orgID {
			t.Fatalf("device group list = %+v, want org %d name %q", view, orgID, wantName)
		}
	}

	listPath := "/api/admin/org/device_group/list"
	assertOwn(loadList(h.tokens["org-admin-a"], listPath+"?page=1&page_size=100&sort_by=name"), h.orgA.Id, h.deviceGroupA.Name)
	assertOwn(loadList(h.tokens["global-admin"], listPath+"?org_id="+fmt.Sprint(h.orgA.Id)+"&page=1&page_size=100"), h.orgA.Id, h.deviceGroupA.Name)
	assertOwn(loadList(h.tokens["global-admin"], listPath+"?org_id="+fmt.Sprint(h.orgB.Id)+"&page=1&page_size=100"), h.orgB.Id, h.deviceGroupB.Name)
	assertOwn(loadList(h.tokens["org-admin-b"], listPath+"?page=1&page_size=100"), h.orgB.Id, h.deviceGroupB.Name)
	status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodGet,
		listPath+"?page=1&page_size=100&org_id="+fmt.Sprint(h.orgB.Id)+"&organization_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"organization_id":%d,"org_id":%d}`, h.orgB.Id, h.orgB.Id),
		map[string]string{"org_id": fmt.Sprint(h.orgB.Id), "X-Org-Id": fmt.Sprint(h.orgB.Id), "X-Organization-Id": fmt.Sprint(h.orgB.Id)})
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("injected device group list status=%d code=%d raw=%s", status, env.Code, raw)
	}
	assertOwn(b3DecodeDeviceGroups(t, env), h.orgA.Id, h.deviceGroupA.Name)

	// Guard matrix across every new device-group route.
	routes := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"list", http.MethodGet, listPath, ""},
		{"detail", http.MethodGet, fmt.Sprintf("/api/admin/org/device_group/detail/%d", h.deviceGroupA.Id), ""},
		{"create", http.MethodPost, "/api/admin/org/device_group/create", `{"name":"b3-denied-create"}`},
		{"update", http.MethodPost, "/api/admin/org/device_group/update", fmt.Sprintf(`{"id":%d,"name":"b3-denied-update"}`, h.deviceGroupA.Id)},
		{"delete", http.MethodPost, "/api/admin/org/device_group/delete", fmt.Sprintf(`{"id":%d}`, h.deviceGroupA.Id)},
	}
	badSelections := []string{
		"", "?org_id=0", "?org_id=abc", "?org_id=999999",
		"?org_id=" + fmt.Sprint(h.orgDisabled.Id),
	}
	for _, route := range routes {
		for _, actor := range []string{"member-a", "b3-operator", "b3-auditor", "b3-disabled-admin"} {
			status, env, raw := h.adminCall(actor, route.method, route.path, route.body)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("denied %s %s %s status=%d code=%d raw=%s, want 403", actor, route.method, route.name, status, env.Code, raw)
			}
		}
		status, env, raw := h.request("", route.method, route.path, route.body, nil)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("anonymous %s status=%d code=%d raw=%s, want 403", route.name, status, env.Code, raw)
		}
		for _, suffix := range badSelections {
			status, env, raw := h.adminCall("global-admin", route.method, route.path+suffix, route.body)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("global admin bad selection %s%s status=%d code=%d raw=%s, want 403", route.name, suffix, status, env.Code, raw)
			}
		}
	}
	var storedA model.DeviceGroup
	if err := h.db.First(&storedA, h.deviceGroupA.Id).Error; err != nil || storedA.Name != h.deviceGroupA.Name {
		t.Fatalf("denied device-group guard calls changed group A = %+v err=%v", storedA, err)
	}
	if err := h.db.Where("name = ?", "b3-denied-create").First(&model.DeviceGroup{}).Error; err == nil {
		t.Fatal("denied device-group create wrote a row")
	}

	// Detail: own, injected, selected and indistinguishable not-found rows.
	detailPath := func(id any) string {
		return "/api/admin/org/device_group/detail/" + fmt.Sprint(id)
	}
	status, env, raw = h.request(h.tokens["org-admin-a"], http.MethodGet,
		detailPath(h.deviceGroupA.Id)+"?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"organization_id":%d}`, h.orgB.Id),
		map[string]string{"org_id": fmt.Sprint(h.orgB.Id), "X-Organization-Id": fmt.Sprint(h.orgB.Id)})
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("own detail status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var ownDetail b3DeviceGroupRow
	if err := json.Unmarshal(env.Data, &ownDetail); err != nil {
		t.Fatal(err)
	}
	if ownDetail.Id != h.deviceGroupA.Id || ownDetail.OrganizationId != h.orgA.Id || ownDetail.Name != h.deviceGroupA.Name {
		t.Fatalf("own detail = %+v", ownDetail)
	}
	b3MustOK(t, h, "global-admin", http.MethodGet, detailPath(h.deviceGroupA.Id)+"?org_id="+fmt.Sprint(h.orgA.Id), "")
	b3MustOK(t, h, "global-admin", http.MethodGet, detailPath(h.deviceGroupB.Id)+"?org_id="+fmt.Sprint(h.orgB.Id), "")
	for _, path := range []string{
		detailPath(h.deviceGroupB.Id) + "?org_id=" + fmt.Sprint(h.orgA.Id),
		detailPath(h.deviceGroupA.Id) + "?org_id=" + fmt.Sprint(h.orgB.Id),
	} {
		status, env, raw := h.adminCall("global-admin", http.MethodGet, path, "")
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("selected foreign detail %s status=%d code=%d msg=%q raw=%s", path, status, env.Code, env.Message, raw)
		}
	}
	var referenceBody string
	for _, path := range []string{
		detailPath(h.deviceGroupB.Id), detailPath(zeroGroup.Id),
		detailPath(999999), detailPath(0), "/api/admin/org/device_group/detail/abc",
	} {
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

	// Create: organization is forced from the resolved context; validation is
	// required-name only (no trim or uniqueness assumption).
	findGroup := func(name string) model.DeviceGroup {
		t.Helper()
		var row model.DeviceGroup
		if err := h.db.Where("name = ?", name).Order("id asc").First(&row).Error; err != nil {
			t.Fatalf("load device group %q: %v", name, err)
		}
		return row
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/org/device_group/create?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"name":"B3 Created A","organization_id":%d,"org_id":%d}`, h.orgB.Id, h.orgB.Id))
	if status != http.StatusOK || env.Code != 0 || string(env.Data) != "null" {
		t.Fatalf("org admin create status=%d code=%d data=%s raw=%s", status, env.Code, string(env.Data), raw)
	}
	createdA := findGroup("B3 Created A")
	if createdA.OrganizationId != h.orgA.Id {
		t.Fatalf("org admin created group = %+v", createdA)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/org/device_group/create?org_id="+fmt.Sprint(h.orgA.Id), `{"name":"B3 Admin Created A"}`)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global admin selected A create status=%d code=%d raw=%s", status, env.Code, raw)
	}
	adminCreatedA := findGroup("B3 Admin Created A")
	if adminCreatedA.OrganizationId != h.orgA.Id {
		t.Fatalf("global admin selected A created group = %+v", adminCreatedA)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/org/device_group/create?org_id="+fmt.Sprint(h.orgB.Id), fmt.Sprintf(`{"name":"B3 Created B","organization_id":%d}`, h.orgA.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global admin selected B create status=%d code=%d raw=%s", status, env.Code, raw)
	}
	createdB := findGroup("B3 Created B")
	if createdB.OrganizationId != h.orgB.Id {
		t.Fatalf("global admin selected B created group = %+v", createdB)
	}
	countBefore := b3CountRows(t, h, &model.DeviceGroup{})
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/device_group/create", `{"name":""}`)
	if status != http.StatusOK || env.Code != 101 || env.Message == "" || b3CountRows(t, h, &model.DeviceGroup{}) != countBefore {
		t.Fatalf("empty name create status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	if status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/device_group/create", `{"name":"   "}`); status != http.StatusOK || env.Code != 0 {
		t.Fatalf("whitespace name create status=%d code=%d raw=%s", status, env.Code, raw)
	}
	whitespace := findGroup("   ")
	if whitespace.OrganizationId != h.orgA.Id || whitespace.Name != "   " {
		t.Fatalf("whitespace name was trimmed or changed: %+v", whitespace)
	}
	for i := 0; i < 2; i++ {
		if status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/device_group/create", `{"name":"B3 Duplicate"}`); status != http.StatusOK || env.Code != 0 {
			t.Fatalf("duplicate create %d status=%d code=%d raw=%s", i, status, env.Code, raw)
		}
	}
	var duplicateCount int64
	if err := h.db.Model(&model.DeviceGroup{}).Where("organization_id = ? AND name = ?", h.orgA.Id, "B3 Duplicate").Count(&duplicateCount).Error; err != nil || duplicateCount != 2 {
		t.Fatalf("duplicate device group count = %d err=%v, want 2", duplicateCount, err)
	}

	// Update: name only and organization fenced; foreign/missing/org-0 rows
	// are indistinguishable and unchanged.
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/org/device_group/update?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"id":%d,"name":"B3 Renamed A","organization_id":%d,"org_id":%d}`, createdA.Id, h.orgB.Id, h.orgB.Id))
	if status != http.StatusOK || env.Code != 0 || string(env.Data) != "null" {
		t.Fatalf("org admin update status=%d code=%d data=%s raw=%s", status, env.Code, string(env.Data), raw)
	}
	var updated model.DeviceGroup
	if err := h.db.First(&updated, createdA.Id).Error; err != nil || updated.Name != "B3 Renamed A" || updated.OrganizationId != h.orgA.Id {
		t.Fatalf("org admin updated group = %+v err=%v", updated, err)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost,
		"/api/admin/org/device_group/update?org_id="+fmt.Sprint(h.orgA.Id),
		fmt.Sprintf(`{"id":%d,"name":"B3 Admin A Renamed"}`, adminCreatedA.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global admin selected A update status=%d code=%d raw=%s", status, env.Code, raw)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost,
		"/api/admin/org/device_group/update?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"id":%d,"name":"B3 Renamed B"}`, createdB.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global admin selected B update status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var storedB model.DeviceGroup
	if err := h.db.First(&storedB, createdB.Id).Error; err != nil || storedB.Name != "B3 Renamed B" || storedB.OrganizationId != h.orgB.Id {
		t.Fatalf("global admin selected B updated group = %+v err=%v", storedB, err)
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/device_group/update",
		fmt.Sprintf(`{"id":%d,"name":""}`, createdA.Id))
	if status != http.StatusOK || env.Code != 101 || env.Message == "" {
		t.Fatalf("empty name update status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	for _, path := range []string{
		fmt.Sprintf("/api/admin/org/device_group/update?org_id=%d", h.orgA.Id),
		"/api/admin/org/device_group/update",
	} {
		body := fmt.Sprintf(`{"id":%d,"name":"forbidden"}`, h.deviceGroupB.Id)
		status, env, raw = h.adminCall("org-admin-a", http.MethodPost, path, body)
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("foreign update %s status=%d code=%d msg=%q raw=%s", path, status, env.Code, env.Message, raw)
		}
	}
	if saved := findGroup(h.deviceGroupB.Name); saved.OrganizationId != h.orgB.Id || saved.Name != h.deviceGroupB.Name {
		t.Fatalf("foreign update changed group = %+v", saved)
	}
	for _, id := range []uint{zeroGroup.Id, 999999} {
		status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/device_group/update",
			fmt.Sprintf(`{"id":%d,"name":"forbidden"}`, id))
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("update %d status=%d code=%d msg=%q raw=%s", id, status, env.Code, env.Message, raw)
		}
	}
	if saved := findGroup(zeroGroup.Name); saved.OrganizationId != 0 || saved.Name != zeroGroup.Name {
		t.Fatalf("org-0 update changed group = %+v", saved)
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/device_group/update", `{"id":0,"name":"nope"}`)
	if status != http.StatusOK || env.Code != 101 || env.Message == "" {
		t.Fatalf("invalid update id status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	if err := h.db.First(&model.DeviceGroup{}, createdA.Id).Error; err != nil {
		t.Fatalf("rejected update removed group A: %v", err)
	}
}

func TestOrgPortalDeviceGroupDeleteScopeAndAudit(t *testing.T) {
	h := newP4Harness(t, true)
	targetA := h.addDeviceGroup(h.orgA.Id, "B3 Delete Target A")
	targetB := h.addDeviceGroup(h.orgB.Id, "B3 Delete Target B")
	zeroGroup := h.addDeviceGroup(0, "B3 Delete Zero")
	grantA := &model.DeviceGroupGrant{DeviceGroupId: targetA.Id, GranteeType: model.GranteeTypeUser, GranteeId: h.memberA.Id}
	grantB := &model.DeviceGroupGrant{DeviceGroupId: targetB.Id, GranteeType: model.GranteeTypeUser, GranteeId: h.memberB.Id}
	for _, grant := range []*model.DeviceGroupGrant{grantA, grantB} {
		if err := h.db.Create(grant).Error; err != nil {
			t.Fatal(err)
		}
	}
	peerOwnA := p6RouterPeer(t, h, "b3-dg-peer-a", 0x71, h.orgA.Id, 0, targetA.Id)
	peerForeignWithA := p6RouterPeer(t, h, "b3-dg-peer-foreign-a", 0x72, h.orgB.Id, 0, targetA.Id)
	peerOwnB := p6RouterPeer(t, h, "b3-dg-peer-b", 0x73, h.orgB.Id, 0, targetB.Id)

	status, env, raw := h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/org/device_group/delete?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"id":%d,"organization_id":%d,"org_id":%d}`, targetA.Id, h.orgB.Id, h.orgB.Id))
	if status != http.StatusOK || env.Code != 0 || string(env.Data) != "null" {
		t.Fatalf("tenant delete status=%d code=%d data=%s raw=%s", status, env.Code, string(env.Data), raw)
	}
	if err := h.db.First(&model.DeviceGroup{}, targetA.Id).Error; err == nil {
		t.Fatal("tenant delete kept group A")
	}
	if saved := loadRouterPeer(t, h, peerOwnA.RowId); saved.GroupId != 0 || saved.OrganizationId != h.orgA.Id {
		t.Fatalf("tenant delete own peer = %+v", saved)
	}
	if saved := loadRouterPeer(t, h, peerForeignWithA.RowId); saved.GroupId != targetA.Id || saved.OrganizationId != h.orgB.Id {
		t.Fatalf("tenant delete mutated foreign peer = %+v", saved)
	}
	var grantCount int64
	if err := h.db.Model(&model.DeviceGroupGrant{}).Where("device_group_id = ?", targetA.Id).Count(&grantCount).Error; err != nil || grantCount != 0 {
		t.Fatalf("tenant delete kept grants = %d err=%v", grantCount, err)
	}
	if err := h.db.Model(&model.DeviceGroupGrant{}).Where("device_group_id = ?", targetB.Id).Count(&grantCount).Error; err != nil || grantCount != 1 {
		t.Fatalf("tenant delete removed foreign grants = %d err=%v", grantCount, err)
	}
	rowsA := b3AuditRows(t, h, h.orgA.Id, model.ServerAuditActionDeviceGroupDelete)
	if len(rowsA) != 1 || rowsA[0].OrganizationId != h.orgA.Id || rowsA[0].OperatorUserId != h.orgAdminA.Id ||
		rowsA[0].Result != model.ServerAuditResultSuccess ||
		rowsA[0].Context != "cleared_peers=1 removed_grants=1" {
		t.Fatalf("tenant delete audit = %+v", rowsA)
	}

	// Foreign and org-0 deletes are indistinguishable not-found results with
	// no mutation or audit entry.
	for _, id := range []uint{targetB.Id, zeroGroup.Id, 999999} {
		status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/device_group/delete",
			fmt.Sprintf(`{"id":%d}`, id))
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("foreign delete %d status=%d code=%d msg=%q raw=%s", id, status, env.Code, env.Message, raw)
		}
	}
	if err := h.db.First(&model.DeviceGroup{}, targetB.Id).Error; err != nil {
		t.Fatalf("foreign delete removed group B: %v", err)
	}
	if err := h.db.First(&model.DeviceGroup{}, zeroGroup.Id).Error; err != nil {
		t.Fatalf("foreign delete removed org-0 group: %v", err)
	}
	if saved := loadRouterPeer(t, h, peerOwnB.RowId); saved.GroupId != targetB.Id || saved.OrganizationId != h.orgB.Id {
		t.Fatalf("foreign delete mutated peer B = %+v", saved)
	}
	if err := h.db.Model(&model.DeviceGroupGrant{}).Where("device_group_id = ?", targetB.Id).Count(&grantCount).Error; err != nil || grantCount != 1 {
		t.Fatalf("foreign delete mutated grants = %d err=%v", grantCount, err)
	}
	if len(b3AuditRows(t, h, h.orgA.Id, model.ServerAuditActionDeviceGroupDelete)) != 1 {
		t.Fatal("foreign delete wrote an audit entry")
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost,
		"/api/admin/org/device_group/delete?org_id="+fmt.Sprint(h.orgA.Id),
		fmt.Sprintf(`{"id":%d}`, targetB.Id))
	if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
		t.Fatalf("selected A foreign delete status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	if err := h.db.First(&model.DeviceGroup{}, targetB.Id).Error; err != nil {
		t.Fatalf("selected A delete removed group B: %v", err)
	}

	status, env, raw = h.adminCall("global-admin", http.MethodPost,
		"/api/admin/org/device_group/delete?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"id":%d}`, targetB.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global admin selected B delete status=%d code=%d raw=%s", status, env.Code, raw)
	}
	if err := h.db.First(&model.DeviceGroup{}, targetB.Id).Error; err == nil {
		t.Fatal("global admin selected B delete kept group B")
	}
	if saved := loadRouterPeer(t, h, peerOwnB.RowId); saved.GroupId != 0 || saved.OrganizationId != h.orgB.Id {
		t.Fatalf("global admin selected B delete peer = %+v", saved)
	}
	if err := h.db.Model(&model.DeviceGroupGrant{}).Where("device_group_id = ?", targetB.Id).Count(&grantCount).Error; err != nil || grantCount != 0 {
		t.Fatalf("global admin selected B delete kept grants = %d err=%v", grantCount, err)
	}
	rowsB := b3AuditRows(t, h, h.orgB.Id, model.ServerAuditActionDeviceGroupDelete)
	if len(rowsB) != 1 || rowsB[0].OrganizationId != h.orgB.Id || rowsB[0].OperatorUserId != h.globalAdmin.Id ||
		rowsB[0].Result != model.ServerAuditResultSuccess || rowsB[0].Context != "cleared_peers=1 removed_grants=1" {
		t.Fatalf("global admin selected B delete audit = %+v", rowsB)
	}
}

func TestOrgPortalDeviceGroupsFeatureAndLicenseGating(t *testing.T) {
	h := newP4Harness(t, true)
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	groupsBefore := b3CountRows(t, h, &model.DeviceGroup{})
	auditsBefore := b3CountRows(t, h, &model.ServerAudit{})
	probes := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"list", http.MethodGet, "/api/admin/org/device_group/list", ""},
		{"detail", http.MethodGet, fmt.Sprintf("/api/admin/org/device_group/detail/%d", h.deviceGroupA.Id), ""},
		{"create", http.MethodPost, "/api/admin/org/device_group/create", `{"name":"B3 Free Create"}`},
		{"update", http.MethodPost, "/api/admin/org/device_group/update", fmt.Sprintf(`{"id":%d,"name":"B3 Free Update"}`, h.deviceGroupA.Id)},
		{"delete", http.MethodPost, "/api/admin/org/device_group/delete", fmt.Sprintf(`{"id":%d}`, h.deviceGroupA.Id)},
	}
	for _, probe := range probes {
		status, env, raw := h.adminCall("org-admin-a", probe.method, probe.path, probe.body)
		if status != http.StatusOK || env.Code != 402 || env.Message != "feature not included in the current license" {
			t.Fatalf("free tier %s status=%d code=%d msg=%q raw=%s", probe.name, status, env.Code, env.Message, raw)
		}
	}
	if b3CountRows(t, h, &model.DeviceGroup{}) != groupsBefore || b3CountRows(t, h, &model.ServerAudit{}) != auditsBefore {
		t.Fatal("free tier feature rejection wrote a row or audit")
	}

	now := time.Now().UTC()
	applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
		Version:       service.LicenseArtifactVersion,
		LicenseId:     "b3-expired-group-license",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "b3-expired-group"},
		Features:      model.LicenseFeatureIDs(),
		IssuedAt:      now.Add(-60 * 24 * time.Hour).Unix(),
		NotBefore:     now.Add(-60 * 24 * time.Hour).Unix(),
		ExpiresAt:     now.Add(-30 * 24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	})
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	status, env, raw := h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/org/device_group/create", `{"name":"B3 Expired Create"}`)
	if status != http.StatusOK || env.Code != 402 || env.Message != "license expired" {
		t.Fatalf("expired create status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	if err := h.db.Where("name = ?", "B3 Expired Create").First(&model.DeviceGroup{}).Error; err == nil {
		t.Fatal("expired create wrote a device group")
	}
	if b3CountRows(t, h, &model.DeviceGroup{}) != groupsBefore || b3CountRows(t, h, &model.ServerAudit{}) != auditsBefore {
		t.Fatal("expired create wrote a row or audit")
	}

	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileOff, true); err != nil {
		t.Fatalf("set profile off: %v", err)
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/org/device_group/create", `{"name":"B3 Profile Off Create"}`)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("profile off create status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var offGroup model.DeviceGroup
	if err := h.db.Where("name = ?", "B3 Profile Off Create").First(&offGroup).Error; err != nil || offGroup.OrganizationId != h.orgA.Id {
		t.Fatalf("profile off created group = %+v err=%v", offGroup, err)
	}
	b3MustOK(t, h, "org-admin-a", http.MethodGet, "/api/admin/org/device_group/list", "")
}

func TestOrgPortalDeviceGroupsFlagOffAndLegacyUnchanged(t *testing.T) {
	h := newP4Harness(t, false)
	zeroGroup := h.addDeviceGroup(0, "B3 FlagOff Zero")
	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/admin/org/device_group/list", ""},
		{http.MethodGet, fmt.Sprintf("/api/admin/org/device_group/detail/%d", h.deviceGroupA.Id), ""},
		{http.MethodPost, "/api/admin/org/device_group/create", `{"name":"B3 Off Org Create"}`},
		{http.MethodPost, "/api/admin/org/device_group/update", fmt.Sprintf(`{"id":%d,"name":"B3 Off Org Update"}`, h.deviceGroupA.Id)},
		{http.MethodPost, "/api/admin/org/device_group/delete", fmt.Sprintf(`{"id":%d}`, h.deviceGroupA.Id)},
	}
	for _, route := range routes {
		for _, actor := range []string{"global-admin", "org-admin-a"} {
			status, _, raw := h.adminCall(actor, route.method, route.path, route.body)
			if status != http.StatusNotFound {
				t.Fatalf("flag off %s %s as %s status=%d raw=%s, want 404", route.method, route.path, actor, status, raw)
			}
		}
	}
	legacy := b3DecodeDeviceGroups(t, b3MustOK(t, h, "global-admin", http.MethodGet,
		"/api/admin/device_group/list?page=1&page_size=100", ""))
	names := b3DeviceGroupNames(legacy)
	for _, name := range []string{h.deviceGroupA.Name, h.deviceGroupB.Name, zeroGroup.Name} {
		if !names[name] {
			t.Fatalf("legacy flag-off device group list missing %q: %v", name, names)
		}
	}
	status, env, raw := h.adminCall("org-admin-a", http.MethodGet, "/api/admin/device_group/list", "")
	if status != http.StatusOK || env.Code != 403 {
		t.Fatalf("legacy flag-off org admin device group list status=%d code=%d raw=%s, want 403", status, env.Code, raw)
	}
	b3MustOK(t, h, "global-admin", http.MethodPost,
		"/api/admin/device_group/create?org_id="+fmt.Sprint(h.orgA.Id), `{"name":"B3 FlagOff Legacy Create"}`)
	var legacyCreated model.DeviceGroup
	if err := h.db.Where("name = ?", "B3 FlagOff Legacy Create").First(&legacyCreated).Error; err != nil || legacyCreated.OrganizationId != 0 {
		t.Fatalf("legacy flag-off created group = %+v err=%v", legacyCreated, err)
	}
}
