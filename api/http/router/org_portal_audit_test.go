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

var orgPortalAuditTables = []string{"login_log", "audit_conn", "audit_file", "server_audit"}

func newOrgPortalAuditHarness(t *testing.T, enabled bool) *orgHarness {
	t.Helper()
	h := newOrgHarness(t, enabled)
	if err := h.db.AutoMigrate(&model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate audit tables: %v", err)
	}
	return h
}

func orgPortalAuditPath(table string) string {
	return "/api/admin/org/" + table + "/list"
}

func orgPortalAuditGUID(ordinal int) string {
	return fmt.Sprintf("%032x", 0x5A00+ordinal)
}

func orgPortalAuditSeed(t *testing.T, h *orgHarness, table, key string, orgID, userID uint, ordinal int) uint {
	t.Helper()
	guid := orgPortalAuditGUID(ordinal)
	var id uint
	switch table {
	case "login_log":
		row := &model.LoginLog{
			OrganizationId: orgID, UserId: userID, Client: model.LoginLogClientWebAdmin,
			Type: model.LoginLogTypeAccount, Ip: "127.0.0.1",
		}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatalf("seed login_log %s: %v", key, err)
		}
		id = row.Id
	case "audit_conn":
		row := &model.AuditConn{
			OrganizationId: orgID, Action: model.AuditActionNew, ConnId: int64(ordinal),
			PeerId: "peer-" + key, FromPeer: "from-" + key, RegistrationGuid: &guid,
			Source: model.AuditSourceClient, Uuid: "uuid-" + key,
		}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatalf("seed audit_conn %s: %v", key, err)
		}
		id = row.Id
	case "audit_file":
		row := &model.AuditFile{
			OrganizationId: orgID, Path: "/" + key, Info: "[]", PeerId: "peer-" + key,
			FromPeer: "from-" + key, RegistrationGuid: &guid, Source: model.AuditSourceClient,
			Uuid: "uuid-" + key,
		}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatalf("seed audit_file %s: %v", key, err)
		}
		id = row.Id
	case "server_audit":
		row := &model.ServerAudit{
			OrganizationId: orgID, OperatorUserId: userID, OperatorName: "op-" + key,
			Action: model.ServerAuditActionPeerDelete, ObjectGuid: &guid,
			ObjectId: "obj-" + key, Result: model.ServerAuditResultSuccess,
		}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatalf("seed server_audit %s: %v", key, err)
		}
		id = row.Id
	default:
		t.Fatalf("unknown audit table %q", table)
	}
	return id
}

func orgPortalAuditCount(t *testing.T, h *orgHarness, table string) int64 {
	t.Helper()
	var value any
	switch table {
	case "login_log":
		value = &model.LoginLog{}
	case "audit_conn":
		value = &model.AuditConn{}
	case "audit_file":
		value = &model.AuditFile{}
	case "server_audit":
		value = &model.ServerAudit{}
	}
	var count int64
	if err := h.db.Model(value).Count(&count).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

type orgPortalAuditRow struct {
	Id             uint   `json:"id"`
	OrganizationId uint   `json:"organization_id"`
	UserId         uint   `json:"user_id"`
	PeerId         string `json:"peer_id"`
	FromPeer       string `json:"from_peer"`
	Guid           string `json:"guid"`
	CreatedAtUnix  *int64 `json:"created_at_unix"`
}

type orgPortalAuditPage struct {
	List     []orgPortalAuditRow `json:"list"`
	Total    int64               `json:"total"`
	Page     int64               `json:"page"`
	PageSize int64               `json:"page_size"`
}

func decodeOrgPortalAuditPage(t *testing.T, env orgEnvelope) orgPortalAuditPage {
	t.Helper()
	var page orgPortalAuditPage
	if err := json.Unmarshal(env.Data, &page); err != nil {
		t.Fatalf("decode org audit list: %v (%s)", err, string(env.Data))
	}
	return page
}

func orgPortalAuditList(t *testing.T, h *orgHarness, token, path string) orgPortalAuditPage {
	t.Helper()
	status, env, raw := h.request(token, http.MethodGet, path, "", nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("GET %s token=%q status=%d code=%d msg=%q raw=%s", path, token, status, env.Code, env.Message, raw)
	}
	return decodeOrgPortalAuditPage(t, env)
}

func expectOrgPortalAuditIDs(t *testing.T, page orgPortalAuditPage, orgID uint, wantIDs ...uint) {
	t.Helper()
	if page.Total != int64(len(wantIDs)) || len(page.List) != len(wantIDs) {
		t.Fatalf("audit page total=%d rows=%d, want %v (%+v)", page.Total, len(page.List), wantIDs, page)
	}
	expectOrgPortalAuditScoped(t, page, orgID, wantIDs, nil)
}

func expectOrgPortalAuditScoped(t *testing.T, page orgPortalAuditPage, orgID uint, mustIDs, forbiddenIDs []uint) {
	t.Helper()
	seen := map[uint]bool{}
	forbidden := map[uint]bool{}
	for _, id := range forbiddenIDs {
		forbidden[id] = true
	}
	for _, row := range page.List {
		if row.OrganizationId != orgID {
			t.Fatalf("audit row %+v leaked organization, want %d", row, orgID)
		}
		if forbidden[row.Id] {
			t.Fatalf("audit page leaked forbidden id %d: %+v", row.Id, page)
		}
		seen[row.Id] = true
	}
	for _, id := range mustIDs {
		if !seen[id] {
			t.Fatalf("audit page %+v missing id %d", page, id)
		}
	}
}

func TestOrgPortalAuditReadsScopeFiltersGuardsAndFeatureGate(t *testing.T) {
	h := newOrgPortalAuditHarness(t, true)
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
	memberB := h.createUser("member-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	disabledOrgAdmin := h.createUser("disabled-org-admin", model.RoleSelfService, disabledOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(disabledOrgAdmin, "disabled-org-token")
	unscoped := h.createUser("unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(unscoped, "unscoped-token")

	rows := map[string]map[string]uint{}
	for i, table := range orgPortalAuditTables {
		rows[table] = map[string]uint{
			"a":    orgPortalAuditSeed(t, h, table, "a", orgA.Id, orgAdminA.Id, i*10+1),
			"b":    orgPortalAuditSeed(t, h, table, "b", orgB.Id, orgAdminB.Id, i*10+2),
			"zero": orgPortalAuditSeed(t, h, table, "zero", 0, 0, i*10+3),
		}
	}
	deletedLoginLog := &model.LoginLog{
		OrganizationId: orgA.Id, UserId: orgAdminA.Id, Client: model.LoginLogClientWebAdmin,
		IsDeleted: model.IsDeletedYes,
	}
	if err := h.db.Create(deletedLoginLog).Error; err != nil {
		t.Fatal(err)
	}

	for i, table := range orgPortalAuditTables {
		ids := rows[table]
		base := orgPortalAuditPath(table)
		t.Run(table, func(t *testing.T) {
			own := orgPortalAuditList(t, h, "org-admin-a-token", base+"?page=1&page_size=100")
			if table == "server_audit" {
				if own.Total < 1 {
					t.Fatalf("server audit own rows = %+v, want seeded row", own)
				}
				expectOrgPortalAuditScoped(t, own, orgA.Id, []uint{ids["a"]}, []uint{ids["b"], ids["zero"]})
			} else {
				expectOrgPortalAuditIDs(t, own, orgA.Id, ids["a"])
			}
			if table == "login_log" {
				if own.Total != 1 || len(own.List) != 1 || own.List[0].UserId != orgAdminA.Id {
					t.Fatalf("login log own rows = %+v, want one non-deleted row", own)
				}
			}
			if table == "audit_conn" {
				row := own.List[0]
				if row.CreatedAtUnix == nil || *row.CreatedAtUnix <= 0 {
					t.Fatalf("audit conn history row missing created_at_unix: %+v", row)
				}
				if row.PeerId != "peer-a" || row.FromPeer != "from-a" || row.Guid != orgPortalAuditGUID(i*10+1) {
					t.Fatalf("audit conn history fields = %+v", row)
				}
			}
			if table == "audit_file" && (own.List[0].PeerId != "peer-a" || own.List[0].FromPeer != "from-a") {
				t.Fatalf("audit file row = %+v", own.List[0])
			}
			if table == "server_audit" && own.List[0].OrganizationId != orgA.Id {
				t.Fatalf("server audit row = %+v", own.List[0])
			}

			injectedPath := base + fmt.Sprintf("?page=1&page_size=100&org_id=%d&organization_id=%d", orgB.Id, orgB.Id)
			status, env, raw := h.request("org-admin-a-token", http.MethodGet, injectedPath, "",
				map[string]string{"org_id": fmt.Sprint(orgB.Id), "X-Organization-Id": fmt.Sprint(orgB.Id)})
			if status != http.StatusOK || env.Code != 0 {
				t.Fatalf("injected list status=%d code=%d raw=%s", status, env.Code, raw)
			}
			injected := decodeOrgPortalAuditPage(t, env)
			if table == "server_audit" {
				expectOrgPortalAuditScoped(t, injected, orgA.Id, []uint{ids["a"]}, []uint{ids["b"], ids["zero"]})
			} else {
				expectOrgPortalAuditIDs(t, injected, orgA.Id, ids["a"])
			}

			selectedB := orgPortalAuditList(t, h, "admin-token",
				base+fmt.Sprintf("?org_id=%d&page=1&page_size=100", orgB.Id))
			selectedA := orgPortalAuditList(t, h, "admin-token",
				base+fmt.Sprintf("?org_id=%d&page=1&page_size=100", orgA.Id))
			if table == "server_audit" {
				expectOrgPortalAuditScoped(t, selectedB, orgB.Id, []uint{ids["b"]}, []uint{ids["a"], ids["zero"]})
				expectOrgPortalAuditScoped(t, selectedA, orgA.Id, []uint{ids["a"]}, []uint{ids["b"], ids["zero"]})
			} else {
				expectOrgPortalAuditIDs(t, selectedB, orgB.Id, ids["b"])
				expectOrgPortalAuditIDs(t, selectedA, orgA.Id, ids["a"])
			}

			// Foreign filter values never cross the organization scope.
			switch table {
			case "login_log":
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+fmt.Sprintf("?user_id=%d", memberB.Id)); page.Total != 0 {
					t.Fatalf("foreign user filter returned rows: %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+fmt.Sprintf("?user_id=%d", orgAdminA.Id)); page.Total != 1 || page.List[0].Id != ids["a"] {
					t.Fatalf("own user filter = %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?created_to=2000-01-01T00:00:00Z"); page.Total != 0 {
					t.Fatalf("foreign created_to range returned rows: %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?created_from=2000-01-01T00:00:00Z"); page.Total != 1 || page.List[0].Id != ids["a"] {
					t.Fatalf("own created_from range = %+v", page)
				}
			case "audit_conn", "audit_file":
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?peer_id=peer-b"); page.Total != 0 {
					t.Fatalf("foreign peer filter returned rows: %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?guid="+orgPortalAuditGUID(i*10+2)); page.Total != 0 {
					t.Fatalf("foreign guid filter returned rows: %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?from_peer=from-b"); page.Total != 0 {
					t.Fatalf("foreign from_peer filter returned rows: %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?peer_id=peer-a"); page.Total != 1 || page.List[0].Id != ids["a"] {
					t.Fatalf("own peer filter = %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?guid="+strings.ToUpper(orgPortalAuditGUID(i*10+1))); page.Total != 1 || page.List[0].Id != ids["a"] {
					t.Fatalf("own case-insensitive guid filter = %+v", page)
				}
			case "server_audit":
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?object_guid="+orgPortalAuditGUID(i*10+2)); page.Total != 0 {
					t.Fatalf("foreign object_guid filter returned rows: %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?object_guid="+orgPortalAuditGUID(i*10+1)); page.Total != 1 || page.List[0].Id != ids["a"] {
					t.Fatalf("own object_guid filter = %+v", page)
				}
				if page := orgPortalAuditList(t, h, "org-admin-a-token", base+"?action="+model.ServerAuditActionPeerDelete); page.Total != 1 {
					t.Fatalf("action filter = %+v", page)
				}
			}

			for _, denied := range []struct {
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
				status, env, raw := h.request(denied.token, http.MethodGet, base, "", nil)
				if status != http.StatusOK || env.Code != 403 {
					t.Fatalf("denied %s %s status=%d code=%d raw=%s, want 403",
						denied.name, table, status, env.Code, raw)
				}
			}
			for _, suffix := range []string{
				"", "?org_id=0", "?org_id=abc", "?org_id=999999",
				fmt.Sprintf("?org_id=%d", disabledOrg.Id),
			} {
				status, env, raw := h.request("admin-token", http.MethodGet, base+suffix, "", nil)
				if status != http.StatusOK || env.Code != 403 {
					t.Fatalf("global admin bad selection %s%s status=%d code=%d raw=%s, want 403",
						table, suffix, status, env.Code, raw)
				}
			}
		})
	}

	// Free tier: connection/file audit require the audit feature while login
	// history and server audit stay readable.
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"audit_conn", "audit_file"} {
		status, env, raw := h.request("org-admin-a-token", http.MethodGet, orgPortalAuditPath(table), "", nil)
		if status != http.StatusOK || env.Code != 402 || env.Message != "feature not included in the current license" {
			t.Fatalf("free tier %s status=%d code=%d msg=%q raw=%s", table, status, env.Code, env.Message, raw)
		}
		status, env, raw = h.request("admin-token", http.MethodGet,
			orgPortalAuditPath(table)+fmt.Sprintf("?org_id=%d", orgA.Id), "", nil)
		if status != http.StatusOK || env.Code != 402 {
			t.Fatalf("free tier selected %s status=%d code=%d raw=%s", table, status, env.Code, raw)
		}
	}
	expectOrgPortalAuditIDs(t, orgPortalAuditList(t, h, "org-admin-a-token", orgPortalAuditPath("login_log")),
		orgA.Id, rows["login_log"]["a"])
	serverReadable := orgPortalAuditList(t, h, "org-admin-a-token",
		orgPortalAuditPath("server_audit")+"?action="+model.ServerAuditActionPeerDelete)
	expectOrgPortalAuditIDs(t, serverReadable, orgA.Id, rows["server_audit"]["a"])
	// Granting audit restores both audit reads; profile off keeps all readable.
	nowUnix := time.Now().UTC().Unix()
	applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
		Version:       service.LicenseArtifactVersion,
		LicenseId:     "org-portal-audit-license",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "org-portal-audit"},
		Features:      []string{model.LicenseFeatureAudit},
		IssuedAt:      nowUnix - 3600,
		NotBefore:     nowUnix - 3600,
		ExpiresAt:     nowUnix + 86400,
		PolicyVersion: "2026.1",
	})
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"audit_conn", "audit_file"} {
		expectOrgPortalAuditIDs(t, orgPortalAuditList(t, h, "org-admin-a-token", orgPortalAuditPath(table)),
			orgA.Id, rows[table]["a"])
	}
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileOff, true); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"audit_conn", "audit_file"} {
		expectOrgPortalAuditIDs(t, orgPortalAuditList(t, h, "org-admin-a-token", orgPortalAuditPath(table)),
			orgA.Id, rows[table]["a"])
	}

	// Read-only surface: no delete, batchDelete or detail routes under /org/.
	countsBefore := map[string]int64{}
	for _, table := range orgPortalAuditTables {
		countsBefore[table] = orgPortalAuditCount(t, h, table)
	}
	for _, table := range orgPortalAuditTables {
		id := rows[table]["a"]
		for _, tc := range []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, "/api/admin/org/" + table + "/delete", fmt.Sprintf(`{"id":%d}`, id)},
			{http.MethodPost, "/api/admin/org/" + table + "/batchDelete", fmt.Sprintf(`{"ids":[%d]}`, id)},
			{http.MethodGet, fmt.Sprintf("/api/admin/org/%s/detail/%d", table, id), ""},
		} {
			for _, token := range []string{"org-admin-a-token", "admin-token"} {
				status, _, raw := h.request(token, tc.method, tc.path, tc.body, nil)
				if status != http.StatusNotFound {
					t.Fatalf("org read-only route %s %s token=%s status=%d raw=%s, want 404",
						tc.method, tc.path, token, status, raw)
				}
			}
		}
		// Legacy delete routes remain admin-only.
		for _, tc := range []struct {
			op   string
			body string
		}{
			{"delete", fmt.Sprintf(`{"id":%d}`, id)},
			{"batchDelete", fmt.Sprintf(`{"ids":[%d]}`, id)},
		} {
			status, env, raw := h.request("org-admin-a-token", http.MethodPost,
				fmt.Sprintf("/api/admin/%s/%s", table, tc.op), tc.body, nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("legacy %s %s as org admin status=%d code=%d raw=%s, want 403",
					table, tc.op, status, env.Code, raw)
			}
		}
	}
	for _, table := range orgPortalAuditTables {
		if got := orgPortalAuditCount(t, h, table); got != countsBefore[table] {
			t.Fatalf("%s rows changed after read-only checks: %d -> %d", table, countsBefore[table], got)
		}
	}
}

func TestOrgPortalAuditRoutesFlagOff(t *testing.T) {
	h := newOrgPortalAuditHarness(t, false)
	org := h.createOrg("Alpha", 0)
	orgAdmin := h.createUser("org-admin-a", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdmin, "org-admin-a-token")
	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	for _, table := range orgPortalAuditTables {
		for _, token := range []string{"org-admin-a-token", "admin-token"} {
			status, _, raw := h.request(token, http.MethodGet, orgPortalAuditPath(table), "", nil)
			if status != http.StatusNotFound {
				t.Fatalf("flag off GET %s token=%s status=%d raw=%s, want 404",
					table, token, status, raw)
			}
		}
	}
}

func TestOrgPortalServerAuditAttributionAndSelectionRead(t *testing.T) {
	h := newP4Harness(t, true)
	if err := h.db.AutoMigrate(&model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate audit tables: %v", err)
	}
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake

	foreignOrdinal, zeroOrdinal := 0x71, 0x72
	for _, seed := range []struct {
		orgID    uint
		action   string
		objectID string
		guid     string
	}{
		{h.orgB.Id, model.ServerAuditActionPeerDelete, "foreign-audit", fmt.Sprintf("%032x", foreignOrdinal)},
		{0, model.ServerAuditActionBackupExport, "zero-audit", fmt.Sprintf("%032x", zeroOrdinal)},
	} {
		guid := seed.guid
		if err := h.db.Create(&model.ServerAudit{
			OrganizationId: seed.orgID, Action: seed.action, ObjectGuid: &guid,
			ObjectId: seed.objectID, Result: model.ServerAuditResultSuccess,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	peer := p6RouterPeer(t, h, "s5-audit-peer", 0x73, h.orgA.Id, 0, 0)
	status, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/assign",
		fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, h.memberA.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("audit fixture peer assign status=%d code=%d raw=%s", status, env.Code, raw)
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/users/create",
		`{"username":"s5-audit-created"}`)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("audit fixture user create status=%d code=%d raw=%s", status, env.Code, raw)
	}
	group := &model.DeviceGroup{OrganizationId: h.orgA.Id, Name: "s5-audit-device-group"}
	if err := h.db.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/device_group/delete",
		fmt.Sprintf(`{"id":%d}`, group.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("audit fixture device group delete status=%d code=%d raw=%s", status, env.Code, raw)
	}

	beforeOrgRead := p6bCountRows(t, h, &model.ServerAudit{})
	page := orgPortalAuditList(t, h.orgHarness, h.tokens["org-admin-a"], "/api/admin/org/server_audit/list?page=1&page_size=100")
	if p6bCountRows(t, h, &model.ServerAudit{}) != beforeOrgRead {
		t.Fatal("org admin server audit read wrote an audit row")
	}
	visibleActions := map[string]uint{}
	for _, row := range page.List {
		var full model.ServerAudit
		if err := h.db.First(&full, row.Id).Error; err != nil {
			t.Fatal(err)
		}
		if full.OrganizationId != h.orgA.Id {
			t.Fatalf("org A server audit list leaked row %+v", full)
		}
		if full.ObjectId == "foreign-audit" || full.ObjectId == "zero-audit" {
			t.Fatalf("org A server audit list leaked foreign/org-0 row %+v", full)
		}
		visibleActions[full.Action]++
	}
	for _, action := range []string{
		model.ServerAuditActionPeerAssign,
		model.ServerAuditActionOrganizationUserCreate,
		model.ServerAuditActionDeviceGroupDelete,
	} {
		if visibleActions[action] == 0 {
			t.Fatalf("org A server audit list missing attributed action %s: %+v", action, visibleActions)
		}
	}

	var beforeTotal, beforeSelect int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&beforeTotal).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Model(&model.ServerAudit{}).
		Where("action = ?", model.ServerAuditActionOrganizationSelect).Count(&beforeSelect).Error; err != nil {
		t.Fatal(err)
	}
	selected := orgPortalAuditList(t, h.orgHarness, h.tokens["global-admin"],
		fmt.Sprintf("/api/admin/org/server_audit/list?org_id=%d&page=1&page_size=100", h.orgA.Id))
	var afterTotal, afterSelect int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&afterTotal).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Model(&model.ServerAudit{}).
		Where("action = ?", model.ServerAuditActionOrganizationSelect).Count(&afterSelect).Error; err != nil {
		t.Fatal(err)
	}
	if afterTotal != beforeTotal+1 || afterSelect != beforeSelect+1 {
		t.Fatalf("global admin selected read wrote unexpected audits total %d->%d select %d->%d",
			beforeTotal, afterTotal, beforeSelect, afterSelect)
	}
	var selectRow model.ServerAudit
	if err := h.db.Where("action = ? AND organization_id = ?",
		model.ServerAuditActionOrganizationSelect, h.orgA.Id).Order("id desc").First(&selectRow).Error; err != nil {
		t.Fatalf("load organization_select audit: %v", err)
	}
	if selectRow.OperatorUserId != h.globalAdmin.Id || !strings.Contains(selectRow.Context, "scope=admin_selected") {
		t.Fatalf("organization_select audit = %+v", selectRow)
	}
	for _, row := range selected.List {
		if row.OrganizationId != h.orgA.Id {
			t.Fatalf("global admin selected A server audit leaked row %+v", row)
		}
	}
}
