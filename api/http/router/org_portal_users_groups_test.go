package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type orgPortalGroupView struct {
	List []struct {
		Id             uint   `json:"id"`
		OrganizationId uint   `json:"organization_id"`
		Name           string `json:"name"`
		Type           int    `json:"type"`
	} `json:"list"`
	Total    int64 `json:"total"`
	Page     int64 `json:"page"`
	PageSize int64 `json:"page_size"`
}

func orgPortalCreateGroup(t *testing.T, h *orgHarness, orgID uint, name string) *model.Group {
	t.Helper()
	group := &model.Group{OrganizationId: orgID, Name: name, Type: model.GroupTypeDefault}
	if err := h.db.Create(group).Error; err != nil {
		t.Fatalf("create group %q: %v", name, err)
	}
	return group
}

func orgPortalDecodeGroups(t *testing.T, env orgEnvelope) orgPortalGroupView {
	t.Helper()
	var view orgPortalGroupView
	if err := json.Unmarshal(env.Data, &view); err != nil {
		t.Fatalf("decode group list: %v (%s)", err, string(env.Data))
	}
	return view
}

func TestOrgPortalUserDetailScopeAndGuardMatrix(t *testing.T) {
	h := newOrgHarness(t, true)
	orgA := h.createOrg("Alpha", 5)
	orgB := h.createOrg("Beta", 5)
	disabledOrg := h.createOrg("Gamma", 5)
	h.setOrgStatus(disabledOrg.Id, model.OrganizationStatusDisabled)

	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	operator := h.createUser("operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(operator, "operator-token")
	auditor := h.createUser("auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(auditor, "auditor-token")
	orgAdminA := h.createUser("org-admin-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminA, "org-admin-a-token")
	memberA := h.createUser("member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.grantToken(memberA, "member-a-token")
	orgAdminB := h.createUser("org-admin-b", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminB, "org-admin-b-token")
	targetB := h.createUser("target-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	disabledOrgAdmin := h.createUser("disabled-org-admin", model.RoleSelfService, disabledOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(disabledOrgAdmin, "disabled-org-token")
	unscoped := h.createUser("unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(unscoped, "unscoped-token")
	staffInOrg := h.createUser("staff-in-org", model.RoleAdmin, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	orgZeroMember := h.createUser("org-zero-member", model.RoleSelfService, 0, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	if err := h.db.Model(&model.User{}).Where("id = ?", memberA.Id).Updates(map[string]any{
		"password": "secret-password-hash", "mfa_secret": "secret-mfa-secret",
	}).Error; err != nil {
		t.Fatal(err)
	}

	detailPath := func(id uint) string {
		return fmt.Sprintf("/api/admin/org/users/detail/%d", id)
	}
	expectEnvelope := func(token, path string, wantCode int) orgEnvelope {
		t.Helper()
		status, env, raw := h.request(token, http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != wantCode {
			t.Fatalf("GET %s token=%q status=%d code=%d msg=%q raw=%s, want code %d",
				path, token, status, env.Code, env.Message, raw, wantCode)
		}
		return env
	}

	ownEnv := expectEnvelope("org-admin-a-token", detailPath(memberA.Id), 0)
	own := orgUserJSONUser(t, ownEnv)
	if own.Id != memberA.Id || own.Username != "member-a" || own.OrganizationId != orgA.Id || own.OrgRole != model.OrgRoleMember {
		t.Fatalf("own member detail = %+v", own)
	}
	ownRaw := string(ownEnv.Data)
	for _, forbidden := range []string{
		"secret-password-hash", "secret-mfa-secret", `"password"`, `"mfa_secret"`,
		`"username_key"`, `"email_key"`, `"email_link_eligible"`,
	} {
		if strings.Contains(ownRaw, forbidden) {
			t.Fatalf("user detail leaked %q: %s", forbidden, ownRaw)
		}
	}
	status, injectedEnv, injectedRaw := h.request("org-admin-a-token", http.MethodGet,
		detailPath(memberA.Id)+fmt.Sprintf("?org_id=%d", orgB.Id), "", map[string]string{
			"org_id": fmt.Sprint(orgB.Id), "X-Organization-Id": fmt.Sprint(orgB.Id),
		})
	if status != http.StatusOK || injectedEnv.Code != 0 {
		t.Fatalf("injected org admin detail status=%d code=%d raw=%s", status, injectedEnv.Code, injectedRaw)
	}
	if injected := orgUserJSONUser(t, injectedEnv); injected.Id != memberA.Id || injected.OrganizationId != orgA.Id {
		t.Fatalf("injected org admin detail = %+v", injected)
	}

	for _, tc := range []struct {
		name  string
		token string
	}{
		{"org_member", "member-a-token"},
		{"operator", "operator-token"},
		{"auditor", "auditor-token"},
		{"unscoped", "unscoped-token"},
		{"disabled org admin", "disabled-org-token"},
		{"anonymous", ""},
	} {
		t.Run("denied "+tc.name, func(t *testing.T) {
			status, env, raw := h.request(tc.token, http.MethodGet, detailPath(memberA.Id), "", nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("denied %s status=%d code=%d msg=%q raw=%s, want code 403",
					tc.name, status, env.Code, env.Message, raw)
			}
		})
	}
	for _, suffix := range []string{
		"", "?org_id=0", "?org_id=abc", "?org_id=999999",
		fmt.Sprintf("?org_id=%d", disabledOrg.Id),
	} {
		expectEnvelope("admin-token", detailPath(memberA.Id)+suffix, 403)
	}
	selectedA := orgUserJSONUser(t, expectEnvelope("admin-token",
		detailPath(memberA.Id)+fmt.Sprintf("?org_id=%d", orgA.Id), 0))
	if selectedA.Id != memberA.Id || selectedA.OrganizationId != orgA.Id {
		t.Fatalf("global admin selected A detail = %+v", selectedA)
	}
	selectedB := orgUserJSONUser(t, expectEnvelope("admin-token",
		detailPath(targetB.Id)+fmt.Sprintf("?org_id=%d", orgB.Id), 0))
	if selectedB.Id != targetB.Id || selectedB.OrganizationId != orgB.Id {
		t.Fatalf("global admin selected B detail = %+v", selectedB)
	}
	expectEnvelope("admin-token", detailPath(targetB.Id)+fmt.Sprintf("?org_id=%d", orgA.Id), 101)
	expectEnvelope("org-admin-b-token", detailPath(targetB.Id), 0)

	notFoundPaths := []struct {
		name string
		path string
	}{
		{"foreign org user", detailPath(targetB.Id)},
		{"global staff in organization", detailPath(staffInOrg.Id)},
		{"global staff org 0", detailPath(admin.Id)},
		{"organization 0 user", detailPath(orgZeroMember.Id)},
		{"missing", detailPath(999999)},
		{"zero id", detailPath(0)},
		{"invalid id", "/api/admin/org/users/detail/abc"},
	}
	var referenceBody string
	for _, tc := range notFoundPaths {
		notFoundStatus, env, raw := h.request("org-admin-a-token", http.MethodGet, tc.path, "", nil)
		if notFoundStatus != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("%s status=%d code=%d msg=%q raw=%s, want 101 Item not found",
				tc.name, notFoundStatus, env.Code, env.Message, raw)
		}
		if referenceBody == "" {
			referenceBody = raw
		} else if raw != referenceBody {
			t.Fatalf("%s response %s differs from identical not-found response %s", tc.name, raw, referenceBody)
		}
	}
}

func TestOrgPortalGroupDirectoryScopeFiltersAndFeatureGate(t *testing.T) {
	h := newOrgHarness(t, true)
	newOrg := func(name string, status int) *model.Organization {
		org := &model.Organization{Name: name, Status: model.OrganizationStatusEnabled}
		if err := h.db.Create(org).Error; err != nil {
			t.Fatalf("create org %q: %v", name, err)
		}
		if status != model.OrganizationStatusEnabled {
			if err := h.db.Model(&model.Organization{}).Where("id = ?", org.Id).
				Update("status", status).Error; err != nil {
				t.Fatalf("set org %q status: %v", name, err)
			}
			org.Status = status
		}
		return org
	}
	orgA := newOrg("Alpha", model.OrganizationStatusEnabled)
	orgB := newOrg("Beta", model.OrganizationStatusEnabled)
	disabledOrg := newOrg("Gamma", model.OrganizationStatusDisabled)

	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	operator := h.createUser("operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(operator, "operator-token")
	auditor := h.createUser("auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(auditor, "auditor-token")
	orgAdminA := h.createUser("org-admin-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminA, "org-admin-a-token")
	memberA := h.createUser("member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.grantToken(memberA, "member-a-token")
	orgAdminB := h.createUser("org-admin-b", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminB, "org-admin-b-token")
	disabledOrgAdmin := h.createUser("disabled-org-admin", model.RoleSelfService, disabledOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(disabledOrgAdmin, "disabled-org-token")
	unscoped := h.createUser("unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(unscoped, "unscoped-token")

	for _, spec := range []struct {
		orgID uint
		name  string
	}{
		{orgA.Id, "Charlie"},
		{orgA.Id, "Alpha"},
		{orgA.Id, "Bravo"},
		{orgA.Id, "Alpine"},
		{orgB.Id, "Foreign Alpha"},
		{orgB.Id, "Foreign Bravo"},
		{0, "Global Alpha"},
		{0, "Global Bravo"},
	} {
		orgPortalCreateGroup(t, h, spec.orgID, spec.name)
	}

	groupListPath := "/api/admin/org/group/list"
	expectCode := func(token, path string, wantCode int) {
		t.Helper()
		status, env, raw := h.request(token, http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != wantCode {
			t.Fatalf("GET %s token=%q status=%d code=%d msg=%q raw=%s, want code %d",
				path, token, status, env.Code, env.Message, raw, wantCode)
		}
	}
	loadGroups := func(token, path string) orgPortalGroupView {
		t.Helper()
		status, env, raw := h.request(token, http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("GET %s token=%q status=%d code=%d msg=%q raw=%s", path, token, status, env.Code, env.Message, raw)
		}
		return orgPortalDecodeGroups(t, env)
	}
	assertNames := func(view orgPortalGroupView, orgID uint, wantNames ...string) {
		t.Helper()
		if int(view.Total) != len(wantNames) || len(view.List) != len(wantNames) {
			t.Fatalf("group view total=%d rows=%d, want %v (%+v)", view.Total, len(view.List), wantNames, view)
		}
		for i, row := range view.List {
			if row.Name != wantNames[i] || row.OrganizationId != orgID {
				t.Fatalf("group row %d = %+v, want name %q org %d", i, row, wantNames[i], orgID)
			}
		}
	}

	own := loadGroups("org-admin-a-token", groupListPath+"?sort_by=name&sort_order=asc")
	assertNames(own, orgA.Id, "Alpha", "Alpine", "Bravo", "Charlie")

	injectedStatus, injectedEnv, injectedRaw := h.request("org-admin-a-token", http.MethodGet,
		groupListPath+fmt.Sprintf("?org_id=%d&organization_id=%d&sort_by=name", orgB.Id, orgB.Id), "",
		map[string]string{"org_id": fmt.Sprint(orgB.Id), "X-Organization-Id": fmt.Sprint(orgB.Id)})
	if injectedStatus != http.StatusOK || injectedEnv.Code != 0 {
		t.Fatalf("injected group list status=%d code=%d raw=%s", injectedStatus, injectedEnv.Code, injectedRaw)
	}
	assertNames(orgPortalDecodeGroups(t, injectedEnv), orgA.Id, "Alpha", "Alpine", "Bravo", "Charlie")

	page1 := loadGroups("org-admin-a-token", groupListPath+"?page=1&page_size=2&sort_by=name&sort_order=asc")
	if page1.Total != 4 || page1.Page != 1 || page1.PageSize != 2 || len(page1.List) != 2 ||
		page1.List[0].Name != "Alpha" || page1.List[1].Name != "Alpine" {
		t.Fatalf("group page 1 = %+v", page1)
	}
	page2 := loadGroups("org-admin-a-token", groupListPath+"?page=2&page_size=2&sort_by=name&sort_order=asc")
	if page2.Total != 4 || page2.Page != 2 || page2.PageSize != 2 || len(page2.List) != 2 ||
		page2.List[0].Name != "Bravo" || page2.List[1].Name != "Charlie" {
		t.Fatalf("group page 2 = %+v", page2)
	}
	desc := loadGroups("org-admin-a-token", groupListPath+"?page=1&page_size=2&sort_by=name&sort_order=desc")
	if len(desc.List) != 2 || desc.List[0].Name != "Charlie" || desc.List[1].Name != "Bravo" {
		t.Fatalf("group desc page = %+v", desc)
	}
	filtered := loadGroups("org-admin-a-token", groupListPath+"?name=Al&sort_by=name&sort_order=asc")
	assertNames(filtered, orgA.Id, "Alpha", "Alpine")

	selectedA := loadGroups("admin-token", groupListPath+fmt.Sprintf("?org_id=%d&sort_by=name", orgA.Id))
	assertNames(selectedA, orgA.Id, "Alpha", "Alpine", "Bravo", "Charlie")
	selectedB := loadGroups("admin-token", groupListPath+fmt.Sprintf("?org_id=%d&sort_by=name", orgB.Id))
	assertNames(selectedB, orgB.Id, "Foreign Alpha", "Foreign Bravo")
	ownB := loadGroups("org-admin-b-token", groupListPath+"?sort_by=name")
	assertNames(ownB, orgB.Id, "Foreign Alpha", "Foreign Bravo")

	for _, tc := range []struct {
		name  string
		token string
	}{
		{"org_member", "member-a-token"},
		{"operator", "operator-token"},
		{"auditor", "auditor-token"},
		{"unscoped", "unscoped-token"},
		{"disabled org admin", "disabled-org-token"},
		{"anonymous", ""},
	} {
		t.Run("denied "+tc.name, func(t *testing.T) {
			status, env, raw := h.request(tc.token, http.MethodGet, groupListPath, "", nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("denied %s status=%d code=%d msg=%q raw=%s, want code 403",
					tc.name, status, env.Code, env.Message, raw)
			}
		})
	}
	for _, suffix := range []string{
		"", "?org_id=0", "?org_id=abc", "?org_id=999999",
		fmt.Sprintf("?org_id=%d", disabledOrg.Id),
	} {
		expectCode("admin-token", groupListPath+suffix, 403)
	}

	for _, mutation := range []string{"create", "update", "delete"} {
		for _, token := range []string{"org-admin-a-token", "admin-token"} {
			path := "/api/admin/org/group/" + mutation
			if token == "admin-token" {
				path += fmt.Sprintf("?org_id=%d", orgA.Id)
			}
			status, _, raw := h.request(token, http.MethodPost, path, `{"id":1,"name":"nope"}`, nil)
			if status != http.StatusNotFound {
				t.Fatalf("org group mutation %s token=%s status=%d raw=%s, want 404", mutation, token, status, raw)
			}
		}
	}

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/admin/group/list", ""},
		{http.MethodGet, "/api/admin/group/detail/1", ""},
		{http.MethodPost, "/api/admin/group/create", `{"name":"nope"}`},
		{http.MethodPost, "/api/admin/group/update", `{"id":1,"name":"nope"}`},
		{http.MethodPost, "/api/admin/group/delete", `{"id":1}`},
	} {
		status, env, raw := h.request("org-admin-a-token", tc.method, tc.path, tc.body, nil)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("org admin reached global group route %s %s status=%d code=%d raw=%s",
				tc.method, tc.path, status, env.Code, raw)
		}
	}

	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	status, env, raw := h.request("org-admin-a-token", http.MethodGet, groupListPath, "", nil)
	if status != http.StatusOK || env.Code != 402 || env.Message != "feature not included in the current license" {
		t.Fatalf("free tier group list status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	detailEnv := h.mustOK("org-admin-a-token", http.MethodGet,
		fmt.Sprintf("/api/admin/org/users/detail/%d", memberA.Id), "", nil)
	if detail := orgUserJSONUser(t, detailEnv); detail.Id != memberA.Id {
		t.Fatalf("free tier user detail = %+v", detail)
	}
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileOff, true); err != nil {
		t.Fatal(err)
	}
	assertNames(loadGroups("org-admin-a-token", groupListPath+"?sort_by=name"), orgA.Id,
		"Alpha", "Alpine", "Bravo", "Charlie")
}

func TestOrgPortalUsersGroupsFlagOff(t *testing.T) {
	h := newOrgHarness(t, false)
	org := &model.Organization{Name: "Alpha", Status: model.OrganizationStatusEnabled}
	if err := h.db.Create(org).Error; err != nil {
		t.Fatal(err)
	}
	orgAdmin := h.createUser("org-admin-a", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdmin, "org-admin-a-token")
	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	ownGroup := orgPortalCreateGroup(t, h, org.Id, "Own")
	globalGroup := orgPortalCreateGroup(t, h, 0, "Global")

	for _, path := range []string{
		fmt.Sprintf("/api/admin/org/users/detail/%d", orgAdmin.Id),
		"/api/admin/org/group/list",
	} {
		for _, token := range []string{"org-admin-a-token", "admin-token"} {
			status, _, raw := h.request(token, http.MethodGet, path, "", nil)
			if status != http.StatusNotFound {
				t.Fatalf("flag off GET %s token=%s status=%d raw=%s, want 404", path, token, status, raw)
			}
		}
	}

	legacyEnv := h.mustOK("admin-token", http.MethodGet, "/api/admin/group/list?sort_by=name", "", nil)
	var legacy orgPortalGroupView
	if err := json.Unmarshal(legacyEnv.Data, &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Total != 2 || len(legacy.List) != 2 {
		t.Fatalf("legacy flag-off group list = %+v, want both groups", legacy)
	}
	seen := map[uint]bool{}
	for _, row := range legacy.List {
		seen[row.Id] = true
	}
	if !seen[ownGroup.Id] || !seen[globalGroup.Id] {
		t.Fatalf("legacy flag-off group list missing rows: %+v", legacy)
	}
}
