package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"rustdesk-server/api/model"
)

func newP5Harness(t *testing.T, enabled bool) *p4Harness {
	t.Helper()
	h := newP4Harness(t, enabled)
	if err := h.db.AutoMigrate(
		&model.AuditConn{}, &model.AuditFile{}, &model.UserGroupRule{}, &model.AccessPolicy{},
	); err != nil {
		t.Fatalf("migrate p5 tables: %v", err)
	}
	return h
}

func (h *p4Harness) p5Token(t *testing.T, name string, role model.Role, orgID uint, orgRole string) string {
	t.Helper()
	u := h.createUser(name, role, orgID, orgRole, model.COMMON_STATUS_ENABLE)
	token := h.newToken(u)
	h.tokens[name] = token
	return token
}

var p5LogNames = []string{"login_log", "audit_conn", "audit_file", "server_audit"}

func p5LogPath(name, op string) string {
	path := fmt.Sprintf("/api/admin/%s/%s", name, op)
	if op == "list" {
		path += "?page=1&page_size=100"
	}
	return path
}

func p5SeedLog(t *testing.T, h *p4Harness, name string, orgID uint) uint {
	t.Helper()
	var id uint
	switch name {
	case "login_log":
		row := &model.LoginLog{OrganizationId: orgID, Client: model.LoginLogClientWebAdmin}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		id = row.Id
	case "audit_conn":
		row := &model.AuditConn{OrganizationId: orgID, Action: model.AuditActionNew, ConnId: 1, Uuid: "p5-uuid"}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		id = row.Id
	case "audit_file":
		row := &model.AuditFile{OrganizationId: orgID, Path: "/p5", Info: "[]"}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		id = row.Id
	case "server_audit":
		row := &model.ServerAudit{
			OrganizationId: orgID, Action: model.ServerAuditActionPeerDelete,
			ObjectId: "p5", Result: model.ServerAuditResultSuccess,
		}
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
		id = row.Id
	}
	return id
}

func p5CountLog(t *testing.T, h *p4Harness, name string) int64 {
	t.Helper()
	var value any
	switch name {
	case "login_log":
		value = &model.LoginLog{}
	case "audit_conn":
		value = &model.AuditConn{}
	case "audit_file":
		value = &model.AuditFile{}
	case "server_audit":
		value = &model.ServerAudit{}
	}
	var n int64
	if err := h.db.Model(value).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

type p5LogRows struct{ a, b, zero uint }

func p5SeedLogRows(t *testing.T, h *p4Harness, name string) p5LogRows {
	t.Helper()
	return p5LogRows{
		a: p5SeedLog(t, h, name, h.orgA.Id), b: p5SeedLog(t, h, name, h.orgB.Id), zero: p5SeedLog(t, h, name, 0),
	}
}

func p5DecodeLogIDs(t *testing.T, raw string, env orgEnvelope) (map[uint]bool, int64) {
	t.Helper()
	var page struct {
		Total int64 `json:"total"`
		List  []struct {
			Id uint `json:"id"`
		} `json:"list"`
	}
	if err := json.Unmarshal(env.Data, &page); err != nil {
		t.Fatalf("decode list %s: %v", raw, err)
	}
	ids := map[uint]bool{}
	for _, row := range page.List {
		ids[row.Id] = true
	}
	return ids, page.Total
}

func p5WantIDs(ids ...uint) map[uint]bool {
	out := map[uint]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func TestP5LogReadVisibilityAndReadOnly(t *testing.T) {
	h := newP5Harness(t, true)
	h.p5Token(t, "p5-auditor", model.RoleAuditor, 0, "")
	h.p5Token(t, "p5-operator", model.RoleOperator, 0, "")
	h.p5Token(t, "p5-disabled-org-admin", model.RoleSelfService, h.orgDisabled.Id, model.OrgRoleAdmin)
	rows := map[string]p5LogRows{}
	for _, name := range p5LogNames {
		rows[name] = p5SeedLogRows(t, h, name)
	}
	for _, name := range p5LogNames {
		t.Run(name, func(t *testing.T) {
			ids := rows[name]
			for _, tc := range []struct {
				actor  string
				want   map[uint]bool
				denied bool
			}{
				{"org-admin-a", p5WantIDs(ids.a), false},
				{"org-admin-b", p5WantIDs(ids.b), false},
				{"global-admin", p5WantIDs(ids.a, ids.b, ids.zero), false},
				{"p5-auditor", p5WantIDs(ids.a, ids.b, ids.zero), false},
				{"member-a", nil, true},
				{"p5-disabled-org-admin", nil, true},
			} {
				status, env, raw := h.adminCall(tc.actor, http.MethodGet, p5LogPath(name, "list"), "")
				if tc.denied {
					if status != http.StatusOK || env.Code != 403 {
						t.Fatalf("%s read as %s = %d code=%d raw=%s", name, tc.actor, status, env.Code, raw)
					}
					continue
				}
				if status != http.StatusOK || env.Code != 0 {
					t.Fatalf("%s read as %s = %d code=%d raw=%s", name, tc.actor, status, env.Code, raw)
				}
				got, total := p5DecodeLogIDs(t, raw, env)
				if !reflect.DeepEqual(got, tc.want) || total != int64(len(tc.want)) {
					t.Fatalf("%s read as %s ids=%v total=%d, want %v", name, tc.actor, got, total, tc.want)
				}
			}
			status, env, raw := h.adminCall("p5-operator", http.MethodGet, p5LogPath(name, "list"), "")
			if name == "login_log" {
				if status != http.StatusOK || env.Code != 0 {
					t.Fatalf("operator login_log = %d code=%d raw=%s", status, env.Code, raw)
				}
				if got, _ := p5DecodeLogIDs(t, raw, env); !reflect.DeepEqual(got, p5WantIDs(ids.a, ids.b, ids.zero)) {
					t.Fatalf("operator login_log ids=%v", got)
				}
			} else if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("operator %s read = %d code=%d raw=%s, want 403", name, status, env.Code, raw)
			}
			for _, actor := range []string{"org-admin-a", "member-a"} {
				for _, call := range []struct{ op, body string }{
					{"delete", fmt.Sprintf(`{"id":%d}`, ids.a)},
					{"batchDelete", fmt.Sprintf(`{"ids":[%d]}`, ids.a)},
				} {
					status, env, raw := h.adminCall(actor, http.MethodPost, p5LogPath(name, call.op), call.body)
					if status != http.StatusOK || env.Code != 403 {
						t.Fatalf("%s %s as %s = %d code=%d raw=%s, want 403", call.op, name, actor, status, env.Code, raw)
					}
				}
			}
			if got := p5CountLog(t, h, name); got != 3 {
				t.Fatalf("%s rows after read-only denials = %d, want 3", name, got)
			}
		})
	}
}

func TestP5LogAdminBatchDelete(t *testing.T) {
	h := newP5Harness(t, true)
	for _, name := range p5LogNames {
		t.Run(name, func(t *testing.T) {
			id := p5SeedLog(t, h, name, h.orgA.Id)
			status, env, raw := h.adminCall("global-admin", http.MethodPost, p5LogPath(name, "batchDelete"),
				fmt.Sprintf(`{"ids":[%d,999999]}`, id))
			if status != http.StatusOK || env.Code != 101 || p5CountLog(t, h, name) != 1 {
				t.Fatalf("flag-on mixed batch = %d code=%d raw=%s count=%d", status, env.Code, raw, p5CountLog(t, h, name))
			}
			status, env, raw = h.adminCall("global-admin", http.MethodPost, p5LogPath(name, "delete"), `{"id":999999}`)
			if status != http.StatusOK || env.Code != 101 || p5CountLog(t, h, name) != 1 {
				t.Fatalf("flag-on missing delete = %d code=%d raw=%s count=%d", status, env.Code, raw, p5CountLog(t, h, name))
			}
			status, env, raw = h.adminCall("global-admin", http.MethodPost, p5LogPath(name, "batchDelete"), fmt.Sprintf(`{"ids":[%d]}`, id))
			if status != http.StatusOK || env.Code != 0 || p5CountLog(t, h, name) != 0 {
				t.Fatalf("flag-on valid batch = %d code=%d raw=%s count=%d", status, env.Code, raw, p5CountLog(t, h, name))
			}
		})
	}
}

func TestP5LogFlagOffGuardsAndLegacyBatch(t *testing.T) {
	off := newP5Harness(t, false)
	off.p5Token(t, "p5-off-operator", model.RoleOperator, 0, "")
	off.p5Token(t, "p5-off-auditor", model.RoleAuditor, 0, "")
	for _, name := range p5LogNames {
		t.Run(name, func(t *testing.T) {
			id := p5SeedLog(t, off, name, off.orgA.Id)
			status, env, raw := off.adminCall("global-admin", http.MethodPost, p5LogPath(name, "batchDelete"),
				fmt.Sprintf(`{"ids":[%d,999999]}`, id))
			if status != http.StatusOK || env.Code != 0 || p5CountLog(t, off, name) != 0 {
				t.Fatalf("flag-off batch = %d code=%d raw=%s count=%d", status, env.Code, raw, p5CountLog(t, off, name))
			}
			for _, actor := range []string{"global-admin", "p5-off-auditor"} {
				if status, env, raw := off.adminCall(actor, http.MethodGet, p5LogPath(name, "list"), ""); status != http.StatusOK || env.Code != 0 {
					t.Fatalf("flag-off %s read = %d code=%d raw=%s", actor, status, env.Code, raw)
				}
			}
			status, env, raw = off.adminCall("p5-off-operator", http.MethodGet, p5LogPath(name, "list"), "")
			if name == "login_log" && (status != http.StatusOK || env.Code != 0) {
				t.Fatalf("flag-off operator login_log = %d code=%d raw=%s", status, env.Code, raw)
			}
			if name != "login_log" && (status != http.StatusOK || env.Code != 403) {
				t.Fatalf("flag-off operator %s = %d code=%d raw=%s", name, status, env.Code, raw)
			}
			for _, actor := range []string{"member-a", "org-admin-a"} {
				if status, env, raw := off.adminCall(actor, http.MethodGet, p5LogPath(name, "list"), ""); status != http.StatusOK || env.Code != 403 {
					t.Fatalf("flag-off %s %s read = %d code=%d raw=%s", actor, name, status, env.Code, raw)
				}
			}
		})
	}
}

func TestP5AccessAdminRouteOrganizationValidation(t *testing.T) {
	h := newP5Harness(t, true)
	groupA2 := &model.Group{Name: "P5 A2", OrganizationId: h.orgA.Id, Type: model.GroupTypeShare}
	groupZero := &model.Group{Name: "P5 Global", OrganizationId: 0, Type: model.GroupTypeShare}
	for _, group := range []*model.Group{groupA2, groupZero} {
		if err := h.db.Create(group).Error; err != nil {
			t.Fatal(err)
		}
	}
	deviceGroupZero := h.addDeviceGroup(0, "P5 DG Global")
	var auditsBefore, rulesBefore, grantsBefore int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&auditsBefore).Error; err != nil ||
		h.db.Model(&model.UserGroupRule{}).Count(&rulesBefore).Error != nil ||
		h.db.Model(&model.DeviceGroupGrant{}).Count(&grantsBefore).Error != nil {
		t.Fatal("count p5 access tables")
	}
	for _, tc := range []struct{ name, path, body string }{
		{"rule cross org", "/api/admin/access/user_group_rule/create", fmt.Sprintf(`{"from_group_id":%d,"to_group_id":%d}`, h.groupA, h.groupB)},
		{"rule org zero", "/api/admin/access/user_group_rule/create", fmt.Sprintf(`{"from_group_id":%d,"to_group_id":%d}`, h.groupA, groupZero.Id)},
		{"grant cross org", "/api/admin/access/device_group_grant/create", fmt.Sprintf(`{"device_group_id":%d,"grantee_type":"user","grantee_id":%d}`, h.deviceGroupA.Id, h.memberB.Id)},
		{"grant org zero", "/api/admin/access/device_group_grant/create", fmt.Sprintf(`{"device_group_id":%d,"grantee_type":"user","grantee_id":%d}`, deviceGroupZero.Id, h.memberA.Id)},
		{"grant global staff", "/api/admin/access/device_group_grant/create", fmt.Sprintf(`{"device_group_id":%d,"grantee_type":"user","grantee_id":%d}`, h.deviceGroupA.Id, h.globalAdmin.Id)},
	} {
		status, env, raw := h.adminCall("global-admin", http.MethodPost, tc.path, tc.body)
		if status != http.StatusOK || env.Code != 101 {
			t.Fatalf("%s = %d code=%d raw=%s", tc.name, status, env.Code, raw)
		}
	}
	var auditsAfter, rulesAfter, grantsAfter int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&auditsAfter).Error; err != nil ||
		h.db.Model(&model.UserGroupRule{}).Count(&rulesAfter).Error != nil ||
		h.db.Model(&model.DeviceGroupGrant{}).Count(&grantsAfter).Error != nil {
		t.Fatal("count p5 access tables after rejections")
	}
	if auditsAfter != auditsBefore || rulesAfter != rulesBefore || grantsAfter != grantsBefore {
		t.Fatalf("rejected access mutations changed rows/audits: audits %d->%d rules %d->%d grants %d->%d",
			auditsBefore, auditsAfter, rulesBefore, rulesAfter, grantsBefore, grantsAfter)
	}
	for _, call := range []struct{ path, body, action string }{
		{"/api/admin/access/user_group_rule/create", fmt.Sprintf(`{"from_group_id":%d,"to_group_id":%d}`, h.groupA, groupA2.Id), model.ServerAuditActionUserGroupRuleCreate},
		{"/api/admin/access/device_group_grant/create", fmt.Sprintf(`{"device_group_id":%d,"grantee_type":"user","grantee_id":%d}`, h.deviceGroupA.Id, h.memberA.Id), model.ServerAuditActionDeviceGroupGrantCreate},
	} {
		status, env, raw := h.adminCall("global-admin", http.MethodPost, call.path, call.body)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("valid own-org access mutation = %d code=%d raw=%s", status, env.Code, raw)
		}
		if rows := h.auditRows(h.orgA.Id, call.action); len(rows) != 1 {
			t.Fatalf("%s org audit rows = %+v", call.action, rows)
		}
	}
	for _, call := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/admin/access/user_group_rule/create", fmt.Sprintf(`{"from_group_id":%d,"to_group_id":%d}`, h.groupA, groupA2.Id)},
		{http.MethodGet, "/api/admin/access/user_group_rule/list", ""},
		{http.MethodGet, "/api/admin/access/device_group_grant/list", ""},
	} {
		status, env, raw := h.adminCall("org-admin-a", call.method, call.path, call.body)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("org admin access route %s = %d code=%d raw=%s, want 403", call.path, status, env.Code, raw)
		}
	}
}
