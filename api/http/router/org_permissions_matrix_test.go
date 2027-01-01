package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type s6RouteSpec struct {
	name    string
	pattern string
	perm    model.OrgPermission
	build   func(t *testing.T, h *p4Harness, seq int) (path, body string)
}

func s6MatrixRoutes() []s6RouteSpec {
	read := func(name, pattern, path string, perm model.OrgPermission) s6RouteSpec {
		return s6RouteSpec{name: name, pattern: http.MethodGet + " " + pattern, perm: perm,
			build: func(_ *testing.T, _ *p4Harness, _ int) (string, string) { return path, "" }}
	}
	return []s6RouteSpec{
		read("current", "/api/admin/org/current", "/api/admin/org/current", model.OrgPermissionRead),
		read("license", "/api/admin/org/license", "/api/admin/org/license", model.OrgPermissionLicenseRead),
		read("users", "/api/admin/org/users", "/api/admin/org/users?page=1&page_size=100", model.OrgPermissionUsersRead),
		{"users/detail", http.MethodGet + " /api/admin/org/users/detail/:id", model.OrgPermissionUsersRead,
			func(t *testing.T, h *p4Harness, _ int) (string, string) {
				return fmt.Sprintf("/api/admin/org/users/detail/%d", h.memberA.Id), ""
			}},
		read("dashboard", "/api/admin/org/dashboard", "/api/admin/org/dashboard", model.OrgPermissionRead),
		read("peer/list", "/api/admin/org/peer/list", "/api/admin/org/peer/list?page=1&page_size=100", model.OrgPermissionDevicesRead),
		{"peer/detail", http.MethodGet + " /api/admin/org/peer/detail/:id", model.OrgPermissionDevicesRead,
			func(t *testing.T, h *p4Harness, _ int) (string, string) {
				return fmt.Sprintf("/api/admin/org/peer/detail/%d", h.peerA.RowId), ""
			}},
		{"peer/status", http.MethodPost + " /api/admin/org/peer/status", model.OrgPermissionDevicesUpdate,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				peer := s5NewPeer(t, h, fmt.Sprintf("s6-status-%d", seq), h.orgA.Id, seq)
				fake := service.AllService.PeerService.Lifecycle.(*p6RouterLifecycle)
				fake.getResults[*peer.Guid] = &service.PeerRegistration{Guid: *peer.Guid, Id: peer.Id, Uuid: peer.Uuid, Status: 1}
				return "/api/admin/org/peer/status", fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId)
			}},
		{"peer/assign", http.MethodPost + " /api/admin/org/peer/assign", model.OrgPermissionDevicesAssign,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				peer := s5NewPeer(t, h, fmt.Sprintf("s6-assign-%d", seq), h.orgA.Id, seq)
				return "/api/admin/org/peer/assign", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, h.memberA.Id)
			}},
		{"peer/delete", http.MethodPost + " /api/admin/org/peer/delete", model.OrgPermissionDevicesDelete,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				peer := s5NewPeer(t, h, fmt.Sprintf("s6-delete-%d", seq), h.orgA.Id, seq)
				return "/api/admin/org/peer/delete", fmt.Sprintf(`{"row_id":%d}`, peer.RowId)
			}},
		read("login_log/list", "/api/admin/org/login_log/list", "/api/admin/org/login_log/list?page=1&page_size=100", model.OrgPermissionAuditRead),
		read("server_audit/list", "/api/admin/org/server_audit/list", "/api/admin/org/server_audit/list?page=1&page_size=100", model.OrgPermissionAuditRead),
		read("audit_conn/list", "/api/admin/org/audit_conn/list", "/api/admin/org/audit_conn/list?page=1&page_size=100", model.OrgPermissionAuditRead),
		read("audit_file/list", "/api/admin/org/audit_file/list", "/api/admin/org/audit_file/list?page=1&page_size=100", model.OrgPermissionAuditRead),
		read("group/list", "/api/admin/org/group/list", "/api/admin/org/group/list?page=1&page_size=100&sort_by=name", model.OrgPermissionGroupsRead),
		read("device_group/list", "/api/admin/org/device_group/list", "/api/admin/org/device_group/list?page=1&page_size=100&sort_by=name", model.OrgPermissionGroupsRead),
		{"device_group/detail", http.MethodGet + " /api/admin/org/device_group/detail/:id", model.OrgPermissionGroupsRead,
			func(t *testing.T, h *p4Harness, _ int) (string, string) {
				return fmt.Sprintf("/api/admin/org/device_group/detail/%d", h.deviceGroupA.Id), ""
			}},
		{"device_group/update", http.MethodPost + " /api/admin/org/device_group/update", model.OrgPermissionGroupsManage,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				group := h.addDeviceGroup(h.orgA.Id, fmt.Sprintf("s6-matrix-update-%d", seq))
				return "/api/admin/org/device_group/update", fmt.Sprintf(`{"id":%d,"name":"s6-matrix-updated-%d"}`, group.Id, seq)
			}},
		{"device_group/delete", http.MethodPost + " /api/admin/org/device_group/delete", model.OrgPermissionGroupsManage,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				group := h.addDeviceGroup(h.orgA.Id, fmt.Sprintf("s6-matrix-delete-%d", seq))
				return "/api/admin/org/device_group/delete", fmt.Sprintf(`{"id":%d}`, group.Id)
			}},
		{"device_group/create", http.MethodPost + " /api/admin/org/device_group/create", model.OrgPermissionGroupsManage,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				return "/api/admin/org/device_group/create", fmt.Sprintf(`{"name":"s6-matrix-create-%d"}`, seq)
			}},
		{"users/create", http.MethodPost + " /api/admin/org/users/create", model.OrgPermissionUsersCreate,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				return "/api/admin/org/users/create", fmt.Sprintf(`{"username":"s6ucreate%d"}`, seq)
			}},
		{"users/update", http.MethodPost + " /api/admin/org/users/update", model.OrgPermissionUsersUpdate,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				target := h.createUser(fmt.Sprintf("s6-tu-%d", seq), model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				return "/api/admin/org/users/update", fmt.Sprintf(`{"id":%d,"email":"s6u%d@example.com"}`, target.Id, seq)
			}},
		{"users/status", http.MethodPost + " /api/admin/org/users/status", model.OrgPermissionUsersUpdate,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				target := h.createUser(fmt.Sprintf("s6-ts-%d", seq), model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				return "/api/admin/org/users/status", fmt.Sprintf(`{"id":%d,"status":2}`, target.Id)
			}},
		{"users/delete", http.MethodPost + " /api/admin/org/users/delete", model.OrgPermissionUsersDelete,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				target := h.createUser(fmt.Sprintf("s6-td-%d", seq), model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				return "/api/admin/org/users/delete", fmt.Sprintf(`{"id":%d}`, target.Id)
			}},
		{"users/changePwd", http.MethodPost + " /api/admin/org/users/changePwd", model.OrgPermissionUsersPasswordReset,
			func(t *testing.T, h *p4Harness, seq int) (string, string) {
				target := h.createUser(fmt.Sprintf("s6-tp-%d", seq), model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				return "/api/admin/org/users/changePwd", fmt.Sprintf(`{"id":%d,"password":"matrix-pass"}`, target.Id)
			}},
	}
}

func s6InjectBody(body string, orgID uint) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return body
	}
	return strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"organization_id":%d,"org_id":%d}`, orgID, orgID)
}

func TestOrgPermissionsRouteMatrixAllRoles(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake
	operatorToken := b3AddActor(t, h, "s6-matrix-operator", model.RoleSelfService, h.orgA.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	auditorToken := b3AddActor(t, h, "s6-matrix-auditor", model.RoleSelfService, h.orgA.Id, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE)
	globalOperatorToken := b3AddActor(t, h, "s6-matrix-global-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	globalAuditorToken := b3AddActor(t, h, "s6-matrix-global-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)

	type actorSpec struct {
		name        string
		token       string
		role        model.Role
		orgRole     string
		globalAdmin bool
	}
	actors := []actorSpec{
		{"global_admin", h.tokens["global-admin"], model.RoleAdmin, "", true},
		{"org_admin", h.tokens["org-admin-a"], model.RoleSelfService, model.OrgRoleAdmin, false},
		{"org_member", h.tokens["member-a"], model.RoleSelfService, model.OrgRoleMember, false},
		{"org_operator", operatorToken, model.RoleSelfService, model.OrgRoleOperator, false},
		{"org_auditor", auditorToken, model.RoleSelfService, model.OrgRoleAuditor, false},
		{"global_operator", globalOperatorToken, model.RoleOperator, "", false},
		{"global_auditor", globalAuditorToken, model.RoleAuditor, "", false},
		{"anonymous", "", "", "", false},
	}

	routes := s6MatrixRoutes()
	if len(routes) != 25 {
		t.Fatalf("matrix route count = %d, want 25", len(routes))
	}
	patterns := map[string]bool{}
	for _, route := range routes {
		if patterns[route.pattern] {
			t.Fatalf("duplicate matrix route pattern %q", route.pattern)
		}
		patterns[route.pattern] = true
	}

	seq := 0
	nextSeq := func() int {
		seq++
		return seq
	}
	headers := map[string]string{
		"org_id": fmt.Sprint(h.orgB.Id), "X-Organization-Id": fmt.Sprint(h.orgB.Id),
		"X-Org-Id": fmt.Sprint(h.orgB.Id),
	}
	for _, route := range routes {
		route := route
		for _, actor := range actors {
			actor := actor
			t.Run(actor.name+"/"+route.name, func(t *testing.T) {
				path, body := route.build(t, h, nextSeq())
				if actor.globalAdmin {
					path = s5WithOrgQuery(path, fmt.Sprint(h.orgA.Id))
				} else if actor.role == model.RoleSelfService {
					path = s5WithOrgQuery(path, fmt.Sprint(h.orgB.Id))
				}
				body = s6InjectBody(body, h.orgB.Id)
				status, env, raw := h.request(actor.token, s6Method(route.pattern), path, body, headers)
				allowed := actor.globalAdmin ||
					(actor.role == model.RoleSelfService && model.ValidOrganizationRole(actor.orgRole) &&
						model.HasOrgPermission(actor.orgRole, route.perm))
				if allowed {
					if status != http.StatusOK || env.Code != 0 {
						t.Fatalf("allowed %s %s actor=%s status=%d code=%d msg=%q raw=%s",
							route.pattern, path, actor.name, status, env.Code, env.Message, raw)
					}
					return
				}
				if status != http.StatusOK || env.Code != 403 {
					t.Fatalf("denied %s %s actor=%s status=%d code=%d msg=%q raw=%s, want 403",
						route.pattern, path, actor.name, status, env.Code, env.Message, raw)
				}
			})
		}
	}

	disabledToken := b3AddActor(t, h, "s6-matrix-disabled-org", model.RoleSelfService, h.orgDisabled.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	if status, env, raw := h.request(disabledToken, http.MethodGet, "/api/admin/org/current", "", nil); status != http.StatusOK || env.Code != 403 {
		t.Fatalf("disabled org principal status=%d code=%d raw=%s, want 403", status, env.Code, raw)
	}
	if status, env, raw := h.request(h.tokens["global-admin"], http.MethodGet,
		fmt.Sprintf("/api/admin/org/current?org_id=%d", h.orgDisabled.Id), "", nil); status != http.StatusOK || env.Code != 403 {
		t.Fatalf("global admin disabled org selection status=%d code=%d raw=%s, want 403", status, env.Code, raw)
	}

	// Flag-off keeps the exact 25 org routes unregistered.
	off := newOrgUsersRouterHarness(t, false)
	offOrg := off.createOrg("Flag Off", 0)
	offUser := off.createUser("s6-off-operator", model.RoleSelfService, offOrg.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	off.grantToken(offUser, "s6-off-token")
	for _, route := range routes {
		method, path, ok := strings.Cut(route.pattern, " ")
		if !ok {
			t.Fatalf("invalid pattern %q", route.pattern)
		}
		path = strings.ReplaceAll(path, ":id", "1")
		status, _, raw := off.request("s6-off-token", method, path, "", nil)
		if status != http.StatusNotFound {
			t.Fatalf("flag off %s %s status=%d raw=%s, want 404", method, path, status, raw)
		}
	}
}

func s6Method(pattern string) string {
	method, _, _ := strings.Cut(pattern, " ")
	return method
}

func TestStage6OrgPrincipalPayload(t *testing.T) {
	h := newOrgUsersRouterHarness(t, true)
	global.ApiInitValidator()
	t.Setenv(utils.SecretEncryptionKeyEnv, "stage6-principal-test-key")
	org := h.createOrg("Stage6 Payload Org", 0)
	password := "stage6-valid-password"
	passwordHash, err := utils.EncryptPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	enabled := model.COMMON_STATUS_ENABLE
	orgAdmin := h.createUser("s6p-org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
	orgOperator := h.createUser("s6p-org-operator", model.RoleSelfService, org.Id, model.OrgRoleOperator, enabled)
	orgAuditor := h.createUser("s6p-org-auditor", model.RoleSelfService, org.Id, model.OrgRoleAuditor, enabled)
	orgMember := h.createUser("s6p-org-member", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
	globalAdmin := h.createUser("s6p-global-admin", model.RoleAdmin, 0, "", enabled)
	globalOperator := h.createUser("s6p-global-operator", model.RoleOperator, org.Id, model.OrgRoleAdmin, enabled)
	globalAuditor := h.createUser("s6p-global-auditor", model.RoleAuditor, org.Id, model.OrgRoleAdmin, enabled)

	type payloadView struct {
		ID                   uint     `json:"id"`
		Token                string   `json:"token"`
		RouteNames           []string `json:"route_names"`
		OrganizationId       *uint    `json:"organization_id"`
		OrgRole              *string  `json:"org_role"`
		OrganizationsEnabled *bool    `json:"organizations_enabled"`
		OrganizationName     *string  `json:"organization_name"`
		OrgPermissions       []string `json:"org_permissions"`
		OrgAssignableRoles   []string `json:"org_assignable_roles"`
	}
	decode := func(t *testing.T, env orgEnvelope) payloadView {
		t.Helper()
		var p payloadView
		if err := json.Unmarshal(env.Data, &p); err != nil {
			t.Fatalf("decode payload: %v (%s)", err, string(env.Data))
		}
		return p
	}
	actors := []struct {
		name           string
		user           *model.User
		token          string
		wantOrgID      uint
		wantOrgRole    string
		wantAssignable []string
	}{
		{"org_admin", orgAdmin, "s6p-token-org-admin", org.Id, model.OrgRoleAdmin, model.OrgRoles()},
		{"org_operator", orgOperator, "s6p-token-org-operator", org.Id, model.OrgRoleOperator, nil},
		{"org_auditor", orgAuditor, "s6p-token-org-auditor", org.Id, model.OrgRoleAuditor, nil},
		{"org_member", orgMember, "s6p-token-org-member", org.Id, model.OrgRoleMember, nil},
		{"global_admin", globalAdmin, "s6p-token-global-admin", 0, "", model.OrgRoles()},
		{"global_operator", globalOperator, "s6p-token-global-operator", 0, "", nil},
		{"global_auditor", globalAuditor, "s6p-token-global-auditor", 0, "", nil},
	}
	check := func(t *testing.T, raw string, p payloadView, actorName string, wantOrgID uint, wantOrgRole string, wantAssignable []string) {
		t.Helper()
		if p.OrganizationsEnabled == nil || !*p.OrganizationsEnabled || p.OrganizationName != nil {
			t.Fatalf("%s org context enabled=%v name=%v", actorName, p.OrganizationsEnabled, p.OrganizationName)
		}
		if wantOrgID == 0 {
			if p.OrganizationId != nil || p.OrgRole != nil {
				t.Fatalf("%s leaked org fields id=%v role=%v", actorName, p.OrganizationId, p.OrgRole)
			}
		} else if p.OrganizationId == nil || *p.OrganizationId != wantOrgID || p.OrgRole == nil || *p.OrgRole != wantOrgRole {
			t.Fatalf("%s org fields id=%v role=%v, want %d/%q", actorName, p.OrganizationId, p.OrgRole, wantOrgID, wantOrgRole)
		}
		wantPermissions := []string{}
		if wantOrgID != 0 {
			wantPermissions = model.OrgPermissionStrings(wantOrgRole)
		}
		if len(wantPermissions) > 0 {
			if !slices.Equal(p.OrgPermissions, wantPermissions) || !strings.Contains(raw, `"org_permissions"`) {
				t.Fatalf("%s org_permissions = %v (raw %s), want %v", actorName, p.OrgPermissions, raw, wantPermissions)
			}
		} else if len(p.OrgPermissions) != 0 || strings.Contains(raw, `"org_permissions"`) {
			t.Fatalf("%s org_permissions must be omitted: %s", actorName, raw)
		}
		if len(wantAssignable) > 0 {
			if !slices.Equal(p.OrgAssignableRoles, wantAssignable) || !strings.Contains(raw, `"org_assignable_roles"`) {
				t.Fatalf("%s org_assignable_roles = %v, want %v", actorName, p.OrgAssignableRoles, wantAssignable)
			}
		} else if len(p.OrgAssignableRoles) != 0 || strings.Contains(raw, `"org_assignable_roles"`) {
			t.Fatalf("%s org_assignable_roles must be omitted: %s", actorName, raw)
		}
		if strings.Contains(raw, `"organization_name"`) {
			t.Fatalf("%s leaked organization_name: %s", actorName, raw)
		}
	}
	for _, actor := range actors {
		stage5SetPassword(t, h, actor.user, passwordHash)
		h.grantToken(actor.user, actor.token)
		wantRoutes := model.RouteNamesForPrincipal(actor.user.Role, actor.user.OrgRole, true)
		status, env, raw := h.request(actor.token, http.MethodGet, "/api/admin/user/current", "", nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("%s current status=%d code=%d raw=%s", actor.name, status, env.Code, raw)
		}
		current := decode(t, env)
		if current.Token != actor.token || !slices.Equal(current.RouteNames, wantRoutes) {
			t.Fatalf("%s current token/routes = %+v, want routes %v", actor.name, current, wantRoutes)
		}
		check(t, string(env.Data), current, actor.name+" current", actor.wantOrgID, actor.wantOrgRole, actor.wantAssignable)

		status, env, raw = h.request("", http.MethodPost, "/api/admin/login",
			fmt.Sprintf(`{"username":%q,"password":%q}`, actor.user.Username, password), nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("%s login status=%d code=%d raw=%s", actor.name, status, env.Code, raw)
		}
		login := decode(t, env)
		if login.Token == "" || !slices.Equal(login.RouteNames, wantRoutes) {
			t.Fatalf("%s login token/routes = %+v, want routes %v", actor.name, login, wantRoutes)
		}
		check(t, string(env.Data), login, actor.name+" login", actor.wantOrgID, actor.wantOrgRole, actor.wantAssignable)
	}
}

func TestOrgPermissionsLegacyDualRoleRoutesRemainOrgAdminOnly(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	operatorToken := b3AddActor(t, h, "s6-legacy-operator", model.RoleSelfService, h.orgA.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	auditorToken := b3AddActor(t, h, "s6-legacy-auditor", model.RoleSelfService, h.orgA.Id, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE)
	peer := p6RouterPeer(t, h, "s6-legacy-peer", 0xE1, h.orgA.Id, 0, 0)
	beforePeer := loadRouterPeer(t, h, peer.RowId)
	var auditsBefore int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&auditsBefore).Error; err != nil {
		t.Fatal(err)
	}
	groupsBefore := b3CountRows(t, h, &model.DeviceGroup{})
	routes := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/admin/peer/list", ""},
		{http.MethodGet, fmt.Sprintf("/api/admin/peer/detail/%d", peer.RowId), ""},
		{http.MethodPost, "/api/admin/peer/update", fmt.Sprintf(`{"row_id":%d,"alias":"x"}`, peer.RowId)},
		{http.MethodPost, "/api/admin/peer/assign", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, h.memberA.Id)},
		{http.MethodPost, "/api/admin/peer/status", fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId)},
		{http.MethodPost, "/api/admin/peer/delete", fmt.Sprintf(`{"row_id":%d}`, peer.RowId)},
		{http.MethodPost, "/api/admin/peer/batchDelete", fmt.Sprintf(`{"row_ids":[%d]}`, peer.RowId)},
		{http.MethodPost, "/api/admin/peer/create", `{"id":"s6-legacy-denied"}`},
		{http.MethodPost, "/api/admin/peer/import", `{"rows":[]}`},
		{http.MethodGet, "/api/admin/device_group/list", ""},
		{http.MethodGet, fmt.Sprintf("/api/admin/device_group/detail/%d", h.deviceGroupA.Id), ""},
		{http.MethodPost, "/api/admin/device_group/create", `{"name":"s6-legacy-denied-create"}`},
		{http.MethodPost, "/api/admin/device_group/update", fmt.Sprintf(`{"id":%d,"name":"s6-legacy-denied-update"}`, h.deviceGroupA.Id)},
		{http.MethodPost, "/api/admin/device_group/delete", fmt.Sprintf(`{"id":%d}`, h.deviceGroupA.Id)},
		{http.MethodGet, "/api/admin/device_token/list", ""},
		{http.MethodGet, "/api/admin/login_log/list", ""},
		{http.MethodGet, "/api/admin/audit_conn/list", ""},
		{http.MethodGet, "/api/admin/audit_file/list", ""},
		{http.MethodGet, "/api/admin/server_audit/list", ""},
	}
	for _, actor := range []string{"org_operator", "org_auditor"} {
		token := operatorToken
		if actor == "org_auditor" {
			token = auditorToken
		}
		for _, route := range routes {
			status, env, raw := h.request(token, route.method, route.path, route.body, nil)
			if status != http.StatusOK || env.Code != 403 || env.Message != "No access" {
				t.Fatalf("legacy %s %s %s status=%d code=%d msg=%q raw=%s, want 403 No access", actor, route.method, route.path, status, env.Code, env.Message, raw)
			}
		}
	}
	if got := loadRouterPeer(t, h, peer.RowId); got.UserId != beforePeer.UserId || got.GroupId != beforePeer.GroupId || got.Alias != beforePeer.Alias {
		t.Fatalf("denied legacy mutations changed peer: %+v", got)
	}
	if got := b3CountRows(t, h, &model.DeviceGroup{}); got != groupsBefore {
		t.Fatalf("denied legacy device group mutations changed count %d -> %d", groupsBefore, got)
	}
	var auditsAfter int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&auditsAfter).Error; err != nil {
		t.Fatal(err)
	}
	if auditsAfter != auditsBefore {
		t.Fatalf("denied legacy mutations wrote audit %d -> %d", auditsBefore, auditsAfter)
	}
	// org_admin remains admitted to legacy dual-role routes.
	if status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodGet, "/api/admin/peer/list", "", nil); status != http.StatusOK || env.Code != 0 {
		t.Fatalf("legacy org_admin peer list status=%d code=%d raw=%s", status, env.Code, raw)
	}
	adminPeer := p6RouterPeer(t, h, "s6-legacy-admin-peer", 0xE2, h.orgA.Id, 0, 0)
	if status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodPost, "/api/admin/peer/assign",
		fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, adminPeer.RowId, h.memberA.Id), nil); status != http.StatusOK || env.Code != 0 {
		t.Fatalf("legacy org_admin peer assign status=%d code=%d raw=%s", status, env.Code, raw)
	}
}

func TestOrgPermissionsPortalDenialsNoSideEffects(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	operatorToken := b3AddActor(t, h, "s6-deny-operator", model.RoleSelfService, h.orgA.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	auditorToken := b3AddActor(t, h, "s6-deny-auditor", model.RoleSelfService, h.orgA.Id, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE)
	peer := p6RouterPeer(t, h, "s6-deny-peer", 0xE3, h.orgA.Id, 0, 0)
	beforePeer := loadRouterPeer(t, h, peer.RowId)
	var auditsBefore int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&auditsBefore).Error; err != nil {
		t.Fatal(err)
	}
	usersBefore := b3CountRows(t, h, &model.User{})
	groupsBefore := b3CountRows(t, h, &model.DeviceGroup{})

	for _, token := range []string{auditorToken, h.tokens["member-a"]} {
		denied := []struct {
			path, body string
		}{
			{"/api/admin/org/device_group/create", `{"name":"s6-portal-denied-create"}`},
			{"/api/admin/org/device_group/update", fmt.Sprintf(`{"id":%d,"name":"s6-portal-denied-update"}`, h.deviceGroupA.Id)},
			{"/api/admin/org/device_group/delete", fmt.Sprintf(`{"id":%d}`, h.deviceGroupA.Id)},
			{"/api/admin/org/peer/assign", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, h.memberA.Id)},
		}
		for _, req := range denied {
			status, env, raw := h.request(token, http.MethodPost, req.path, req.body, nil)
			if status != http.StatusOK || env.Code != 403 || env.Message != "No access" {
				t.Fatalf("portal %s status=%d code=%d msg=%q raw=%s, want 403 No access", req.path, status, env.Code, env.Message, raw)
			}
		}
	}
	// org_operator lacks all org user mutation permissions.
	for _, req := range []struct{ path, body string }{
		{"/api/admin/org/users/create", `{"username":"s6-portal-denied-user"}`},
		{"/api/admin/org/users/update", fmt.Sprintf(`{"id":%d,"email":"denied@example.com"}`, h.memberA.Id)},
		{"/api/admin/org/users/status", fmt.Sprintf(`{"id":%d,"status":2}`, h.memberA.Id)},
		{"/api/admin/org/users/delete", fmt.Sprintf(`{"id":%d}`, h.memberA.Id)},
		{"/api/admin/org/users/changePwd", fmt.Sprintf(`{"id":%d,"password":"denied-pass"}`, h.memberA.Id)},
	} {
		status, env, raw := h.request(operatorToken, http.MethodPost, req.path, req.body, nil)
		if status != http.StatusOK || env.Code != 403 || env.Message != "No access" {
			t.Fatalf("portal %s status=%d code=%d msg=%q raw=%s, want 403 No access", req.path, status, env.Code, env.Message, raw)
		}
	}
	if got := loadRouterPeer(t, h, peer.RowId); got.UserId != beforePeer.UserId || got.GroupId != beforePeer.GroupId || got.AssignmentState != beforePeer.AssignmentState {
		t.Fatalf("denied portal peer assign changed peer: %+v", got)
	}
	var storedGroup model.DeviceGroup
	if err := h.db.First(&storedGroup, h.deviceGroupA.Id).Error; err != nil || storedGroup.Name != h.deviceGroupA.Name {
		t.Fatalf("denied portal device group mutation changed row: %+v err=%v", storedGroup, err)
	}
	if got := b3CountRows(t, h, &model.User{}); got != usersBefore {
		t.Fatalf("denied portal user mutations changed user count %d -> %d", usersBefore, got)
	}
	if got := b3CountRows(t, h, &model.DeviceGroup{}); got != groupsBefore {
		t.Fatalf("denied portal device group mutations changed count %d -> %d", groupsBefore, got)
	}
	var storedMember model.User
	if err := h.db.First(&storedMember, h.memberA.Id).Error; err != nil || storedMember.Email != "" || storedMember.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("denied portal user mutation changed target: %+v err=%v", storedMember, err)
	}
	var auditsAfter int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&auditsAfter).Error; err != nil {
		t.Fatal(err)
	}
	if auditsAfter != auditsBefore {
		t.Fatalf("denied portal mutations wrote audit %d -> %d", auditsBefore, auditsAfter)
	}
}

func TestOrgDelegatedRolesRemainPersonalAndSharePickerClosed(t *testing.T) {
	h := newP4Harness(t, true)
	operatorToken := b3AddActor(t, h, "s6-personal-operator", model.RoleSelfService, h.orgA.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	auditorToken := b3AddActor(t, h, "s6-personal-auditor", model.RoleSelfService, h.orgA.Id, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE)
	for name, token := range map[string]string{"operator": operatorToken, "auditor": auditorToken} {
		for _, path := range []string{"/api/admin/user/current", "/api/admin/my/address_book/list?page=1&page_size=10"} {
			status, env, raw := h.request(token, http.MethodGet, path, "", nil)
			if status != http.StatusOK || env.Code != 0 {
				t.Fatalf("%s personal route %s status=%d code=%d raw=%s", name, path, status, env.Code, raw)
			}
		}
		status, env, raw := h.request(token, http.MethodPost, "/api/admin/my/groupUsers", "", nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("%s share picker status=%d code=%d raw=%s", name, status, env.Code, raw)
		}
		for _, leaked := range []string{"p4-org-admin-a", "p4-member-a", "p4-org-admin-b", "p4-member-b"} {
			if strings.Contains(raw, leaked) {
				t.Fatalf("%s share picker widened to org directory (%q): %s", name, leaked, raw)
			}
		}
	}
}
