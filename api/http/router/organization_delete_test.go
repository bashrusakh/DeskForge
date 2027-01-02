package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"rustdesk-server/api/model"
)

func newOrganizationDeleteHarness(t *testing.T, enabled bool) *orgHarness {
	t.Helper()
	h := newOrgHarness(t, enabled)
	if err := h.db.AutoMigrate(
		&model.UserGroupRule{}, &model.DeviceGroupGrant{},
		&model.AuditConn{}, &model.AuditFile{},
	); err != nil {
		t.Fatalf("migrate organization delete tables: %v", err)
	}
	return h
}

func organizationDeleteRowCount(t *testing.T, h *orgHarness, value any, query string, args ...any) int64 {
	t.Helper()
	var count int64
	tx := h.db.Model(value)
	if query != "" {
		tx = tx.Where(query, args...)
	}
	if err := tx.Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

type organizationDeleteHistoryRow struct {
	Id             uint   `json:"id"`
	OrganizationId uint   `json:"organization_id"`
	Action         string `json:"action"`
	ObjectId       string `json:"object_id"`
	OperatorUserId uint   `json:"operator_user_id"`
	OperatorName   string `json:"operator_name"`
	Result         string `json:"result"`
	Context        string `json:"context"`
}

func organizationDeleteHistory(t *testing.T, h *orgHarness, token, path string) []organizationDeleteHistoryRow {
	t.Helper()
	env := h.mustOK(token, http.MethodGet, path, "", nil)
	var page struct {
		List []organizationDeleteHistoryRow `json:"list"`
	}
	if err := json.Unmarshal(env.Data, &page); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return page.List
}

func organizationDeleteHas(rows []organizationDeleteHistoryRow, match func(organizationDeleteHistoryRow) bool) bool {
	for _, row := range rows {
		if match(row) {
			return true
		}
	}
	return false
}

func organizationDeleteHasID(rows []organizationDeleteHistoryRow, id, orgID uint) bool {
	return organizationDeleteHas(rows, func(row organizationDeleteHistoryRow) bool {
		return row.Id == id && row.OrganizationId == orgID
	})
}

func organizationDeleteHasAudit(rows []organizationDeleteHistoryRow, objectID string, operatorID uint, context string) bool {
	return organizationDeleteHas(rows, func(row organizationDeleteHistoryRow) bool {
		return row.Action == model.ServerAuditActionOrganizationDelete && row.OrganizationId == 0 &&
			row.ObjectId == objectID && row.OperatorUserId == operatorID &&
			row.Result == model.ServerAuditResultSuccess && row.Context == context
	})
}

func TestOrganizationDeleteRouteSuccessAuditAndHistoryVisibility(t *testing.T) {
	h := newOrganizationDeleteHarness(t, true)
	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	globalOperator := h.createUser("global-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(globalOperator, "global-operator-token")
	globalAuditor := h.createUser("global-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(globalAuditor, "global-auditor-token")
	h.createOrg("Default Org", 0)
	controlOrg := h.createOrg("Control Org", 0)
	controlAdmin := h.createUser("control-admin", model.RoleSelfService, controlOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(controlAdmin, "control-admin-token")
	target := h.createOrg("Delete Me", 0)
	h.setOrgStatus(target.Id, model.OrganizationStatusDisabled)

	targetGroups := make([]model.Group, 0, 2)
	controlGroups := make([]model.Group, 0, 2)
	if err := h.db.Where("organization_id = ?", target.Id).Order("id asc").Find(&targetGroups).Error; err != nil || len(targetGroups) != 2 {
		t.Fatalf("target groups = %+v err=%v", targetGroups, err)
	}
	if err := h.db.Where("organization_id = ?", controlOrg.Id).Order("id asc").Find(&controlGroups).Error; err != nil || len(controlGroups) != 2 {
		t.Fatalf("control groups = %+v err=%v", controlGroups, err)
	}
	rule := &model.UserGroupRule{FromGroupId: targetGroups[0].Id, ToGroupId: controlGroups[0].Id}
	deviceGroup := h.addDeviceGroup(controlOrg.Id, "Control Devices")
	grant := &model.DeviceGroupGrant{
		DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: targetGroups[0].Id,
	}
	loginLog := &model.LoginLog{
		OrganizationId: target.Id, UserId: admin.Id, Client: model.LoginLogClientWebAdmin,
		Type: model.LoginLogTypeAccount, Ip: "127.0.0.1",
	}
	auditConn := &model.AuditConn{OrganizationId: target.Id, Action: model.AuditActionNew, ConnId: 1, PeerId: "history-peer", Uuid: "history-uuid"}
	auditFile := &model.AuditFile{OrganizationId: target.Id, Path: "/history", Info: "[]", PeerId: "history-peer", Uuid: "history-uuid"}
	targetAudit := &model.ServerAudit{
		OrganizationId: target.Id, OperatorUserId: admin.Id, OperatorName: admin.Username,
		Action: model.ServerAuditActionPeerDelete, ObjectId: "history",
		Result: model.ServerAuditResultSuccess, Context: "scope=history",
	}
	controlAudit := &model.ServerAudit{
		OrganizationId: controlOrg.Id, OperatorUserId: admin.Id, OperatorName: admin.Username,
		Action: model.ServerAuditActionPeerDelete, ObjectId: "control",
		Result: model.ServerAuditResultSuccess, Context: "scope=control",
	}
	for _, row := range []any{rule, grant, loginLog, auditConn, auditFile, targetAudit, controlAudit} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	h.mustOK("admin-token", http.MethodPost, "/api/admin/organization/delete", fmt.Sprintf(`{"id":%d}`, target.Id), nil)

	if organizationDeleteRowCount(t, h, &model.Organization{}, "id = ?", target.Id) != 0 ||
		organizationDeleteRowCount(t, h, &model.Group{}, "organization_id = ?", target.Id) != 0 ||
		organizationDeleteRowCount(t, h, &model.UserGroupRule{}, "id = ?", rule.Id) != 0 ||
		organizationDeleteRowCount(t, h, &model.DeviceGroupGrant{}, "id = ?", grant.Id) != 0 ||
		organizationDeleteRowCount(t, h, &model.Organization{}, "id = ?", controlOrg.Id) != 1 ||
		organizationDeleteRowCount(t, h, &model.Group{}, "organization_id = ?", controlOrg.Id) != 2 {
		t.Fatal("organization delete changed unexpected rows")
	}
	wantContext := "cleared_users=0 deleted_groups=2 removed_rules=1 removed_grants=1"
	deleteAudits := h.auditRows(0, model.ServerAuditActionOrganizationDelete)
	if len(deleteAudits) != 1 || deleteAudits[0].OrganizationId != 0 ||
		deleteAudits[0].ObjectId != fmt.Sprint(target.Id) || deleteAudits[0].OperatorUserId != admin.Id ||
		deleteAudits[0].OperatorName != admin.Username || deleteAudits[0].Result != model.ServerAuditResultSuccess ||
		deleteAudits[0].Context != wantContext {
		t.Fatalf("organization delete audits = %+v", deleteAudits)
	}

	adminAudits := organizationDeleteHistory(t, h, "admin-token", "/api/admin/server_audit/list?page=1&page_size=100")
	if !organizationDeleteHasAudit(adminAudits, fmt.Sprint(target.Id), admin.Id, wantContext) ||
		!organizationDeleteHasID(adminAudits, targetAudit.Id, target.Id) {
		t.Fatal("admin server audit list missing delete audit or retained history")
	}
	auditorAudits := organizationDeleteHistory(t, h, "global-auditor-token", "/api/admin/server_audit/list?page=1&page_size=100")
	if !organizationDeleteHasAudit(auditorAudits, fmt.Sprint(target.Id), admin.Id, wantContext) ||
		!organizationDeleteHasID(auditorAudits, targetAudit.Id, target.Id) {
		t.Fatal("auditor server audit list missing delete audit or retained history")
	}
	legacyHistory := []struct {
		name  string
		path  string
		id    uint
		orgID uint
	}{
		{"login_log", "/api/admin/login_log/list?page=1&page_size=100", loginLog.Id, target.Id},
		{"audit_conn", "/api/admin/audit_conn/list?page=1&page_size=100", auditConn.Id, target.Id},
		{"audit_file", "/api/admin/audit_file/list?page=1&page_size=100", auditFile.Id, target.Id},
	}
	for _, token := range []string{"admin-token", "global-auditor-token"} {
		for _, entry := range legacyHistory {
			if !organizationDeleteHasID(organizationDeleteHistory(t, h, token, entry.path), entry.id, entry.orgID) {
				t.Fatalf("%s %s missing retained row %d", token, entry.name, entry.id)
			}
		}
	}
	if !organizationDeleteHasID(organizationDeleteHistory(t, h, "global-operator-token",
		"/api/admin/login_log/list?page=1&page_size=100"), loginLog.Id, target.Id) {
		t.Fatal("global operator login log list missing retained history")
	}
	for _, path := range []string{"/api/admin/server_audit/list", "/api/admin/audit_conn/list", "/api/admin/audit_file/list"} {
		if status, env, raw := h.request("global-operator-token", http.MethodGet, path, "", nil); status != http.StatusOK || env.Code != 403 {
			t.Fatalf("global operator %s status=%d code=%d raw=%s, want 403", path, status, env.Code, raw)
		}
	}

	if status, env, raw := h.request("admin-token", http.MethodGet, "/api/admin/organization/detail/"+fmt.Sprint(target.Id), "", nil); status != http.StatusOK || env.Code != 101 {
		t.Fatalf("deleted organization detail status=%d code=%d raw=%s, want 101", status, env.Code, raw)
	}
	for _, path := range []string{
		"/api/admin/org/current?org_id=" + fmt.Sprint(target.Id),
		"/api/admin/org/server_audit/list?org_id=" + fmt.Sprint(target.Id),
	} {
		if status, env, raw := h.request("admin-token", http.MethodGet, path, "", nil); status != http.StatusOK || env.Code != 403 {
			t.Fatalf("deleted organization portal %s status=%d code=%d raw=%s, want 403", path, status, env.Code, raw)
		}
	}
	controlPortalAudits := organizationDeleteHistory(t, h, "control-admin-token",
		"/api/admin/org/server_audit/list?page=1&page_size=100&org_id="+fmt.Sprint(target.Id))
	controlLegacyAudits := organizationDeleteHistory(t, h, "control-admin-token", "/api/admin/server_audit/list?page=1&page_size=100")
	if !organizationDeleteHasID(controlPortalAudits, controlAudit.Id, controlOrg.Id) ||
		organizationDeleteHas(controlPortalAudits, func(row organizationDeleteHistoryRow) bool { return row.OrganizationId == target.Id }) ||
		!organizationDeleteHasID(controlLegacyAudits, controlAudit.Id, controlOrg.Id) ||
		organizationDeleteHas(controlLegacyAudits, func(row organizationDeleteHistoryRow) bool {
			return row.OrganizationId == target.Id || row.OrganizationId == 0
		}) {
		t.Fatalf("control organization audit scoping portal=%+v legacy=%+v", controlPortalAudits, controlLegacyAudits)
	}
}

func TestOrganizationDeleteRouteAccessAndFlagOff(t *testing.T) {
	h := newOrganizationDeleteHarness(t, true)
	createActor := func(username string, role model.Role, orgID uint, orgRole, token string) {
		t.Helper()
		h.grantToken(h.createUser(username, role, orgID, orgRole, model.COMMON_STATUS_ENABLE), token)
	}
	createActor("global-operator", model.RoleOperator, 0, "", "operator-token")
	createActor("global-auditor", model.RoleAuditor, 0, "", "auditor-token")
	controlOrg := h.createOrg("Control Org", 0)
	createActor("control-admin", model.RoleSelfService, controlOrg.Id, model.OrgRoleAdmin, "org-admin-token")
	createActor("control-member", model.RoleSelfService, controlOrg.Id, model.OrgRoleMember, "org-member-token")
	createActor("control-operator", model.RoleSelfService, controlOrg.Id, model.OrgRoleOperator, "org-operator-token")
	createActor("control-auditor", model.RoleSelfService, controlOrg.Id, model.OrgRoleAuditor, "org-auditor-token")
	target := h.createOrg("Disabled Target", 0)
	h.setOrgStatus(target.Id, model.OrganizationStatusDisabled)

	for _, actor := range []struct{ name, token string }{
		{"org_admin", "org-admin-token"},
		{"org_member", "org-member-token"},
		{"org_operator", "org-operator-token"},
		{"org_auditor", "org-auditor-token"},
		{"global_operator", "operator-token"},
		{"global_auditor", "auditor-token"},
		{"anonymous", ""},
	} {
		if status, env, raw := h.request(actor.token, http.MethodPost, "/api/admin/organization/delete",
			fmt.Sprintf(`{"id":%d}`, target.Id), nil); status != http.StatusOK || env.Code != 403 {
			t.Fatalf("%s organization delete status=%d code=%d raw=%s, want 403", actor.name, status, env.Code, raw)
		}
	}
	if organizationDeleteRowCount(t, h, &model.Organization{}, "id = ?", target.Id) != 1 ||
		len(h.auditRows(0, model.ServerAuditActionOrganizationDelete)) != 0 {
		t.Fatal("denied organization deletes changed state or wrote audit")
	}

	off := newOrganizationDeleteHarness(t, false)
	offAdmin := off.createUser("off-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	off.grantToken(offAdmin, "off-admin-token")
	offOrg := off.createOrg("Flag Off Org", 0)
	if status, _, raw := off.request("off-admin-token", http.MethodPost, "/api/admin/organization/delete",
		fmt.Sprintf(`{"id":%d}`, offOrg.Id), nil); status != http.StatusNotFound {
		t.Fatalf("flag-off organization delete status=%d raw=%s, want 404", status, raw)
	}
}

func TestOrganizationDeleteRouteValidationAndPreconditionErrors(t *testing.T) {
	h := newOrganizationDeleteHarness(t, true)
	admin := h.createUser("admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	defaultOrg := h.createOrg("Default Org", 0)
	h.setOrgStatus(defaultOrg.Id, model.OrganizationStatusDisabled)
	enabledOrg := h.createOrg("Enabled Org", 0)
	usedOrg := h.createOrg("Used Org", 0)
	h.setOrgStatus(usedOrg.Id, model.OrganizationStatusDisabled)
	h.createUser("used-member", model.RoleSelfService, usedOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)

	for _, tc := range []struct {
		name    string
		body    string
		code    int
		message string
	}{
		{"missing id", `{}`, 101, "organization id is required"},
		{"zero id", `{"id":0}`, 101, "organization id is required"},
		{"malformed body", `{"id":`, 101, ""},
		{"missing organization", `{"id":999999}`, 101, "Item not found"},
		{"enabled organization", fmt.Sprintf(`{"id":%d}`, enabledOrg.Id), 101, "organization must be disabled before deletion"},
		{"default organization", fmt.Sprintf(`{"id":%d}`, defaultOrg.Id), 101, "default organization cannot be deleted"},
		{"non-empty organization", fmt.Sprintf(`{"id":%d}`, usedOrg.Id), 101, "organization is not empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, env, raw := h.request("admin-token", http.MethodPost, "/api/admin/organization/delete", tc.body, nil)
			if status != http.StatusOK || env.Code != tc.code {
				t.Fatalf("status=%d code=%d raw=%s, want code %d", status, env.Code, raw, tc.code)
			}
			if tc.message != "" && env.Message != tc.message {
				t.Fatalf("message = %q, want %q", env.Message, tc.message)
			}
		})
	}
	if organizationDeleteRowCount(t, h, &model.Organization{}, "") != 3 ||
		len(h.auditRows(0, model.ServerAuditActionOrganizationDelete)) != 0 {
		t.Fatal("rejected organization deletes changed state or wrote audit")
	}
}
