package router

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestP3LegacyUserCreateAndUpdateCurrentFlagOn(t *testing.T) {
	h := newOrgUsersRouterHarness(t, true)
	global.ApiInitValidator()
	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")

	for _, body := range []string{
		`{"username":"legacy-self","email":"legacy@example.com","group_id":1,"status":1}`,
		`{"username":"legacy-self-explicit","email":"legacy@example.com","group_id":1,"status":1,"role":"self-service"}`,
	} {
		status, env, raw := h.request("admin-token", http.MethodPost, "/api/admin/user/create", body, nil)
		if status != http.StatusOK || env.Code == 0 || !strings.Contains(env.Message, "/api/admin/org/users/create") {
			t.Fatalf("legacy self-service create status=%d code=%d raw=%s", status, env.Code, raw)
		}
	}
	var legacyCount int64
	if err := h.db.Model(&model.User{}).Where("username LIKE ?", "legacy-self%").Count(&legacyCount).Error; err != nil || legacyCount != 0 {
		t.Fatalf("legacy self-service users stored = %d (%v)", legacyCount, err)
	}
	status, env, raw := h.request("admin-token", http.MethodPost, "/api/admin/user/create",
		`{"username":"legacy-staff","email":"legacy-staff@example.com","group_id":1,"status":1,"role":"operator"}`, nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("legacy global staff create status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var staff model.User
	if err := h.db.Where("username = ?", "legacy-staff").First(&staff).Error; err != nil ||
		staff.OrganizationId != 0 || staff.Role != model.RoleOperator || !staff.EmailLinkEligible ||
		staff.EmailKey == nil || *staff.EmailKey != *service.CanonicalIdentityKey("legacy-staff@example.com") {
		t.Fatalf("legacy staff user = %+v err=%v", staff, err)
	}
	status, env, raw = h.request("admin-token", http.MethodPost, "/api/admin/user/update",
		fmt.Sprintf(`{"id":%d,"username":"legacy-staff","group_id":1,"status":1,"role":"self-service"}`, staff.Id), nil)
	if status != http.StatusOK || env.Code != 101 || !strings.Contains(env.Message, "global staff account must belong to an organization") {
		t.Fatalf("flag-on legacy staff demotion status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	var staffAfter model.User
	if err := h.db.First(&staffAfter, staff.Id).Error; err != nil ||
		staffAfter.Role != model.RoleOperator || staffAfter.OrganizationId != 0 {
		t.Fatalf("refused demotion changed legacy staff = %+v err=%v", staffAfter, err)
	}

	orgA := h.createOrg("P3 Route A", 0)
	orgB := h.createOrg("P3 Route B", 0)
	member := h.createUser("route-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.grantToken(member, "member-token")
	taken := h.createUser("route-taken", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	other := h.createUser("route-other", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	for id, email := range map[uint]string{member.Id: "member@example.com", taken.Id: "taken@example.com", other.Id: "other@example.com"} {
		if err := h.db.Model(&model.User{}).Where("id = ?", id).Updates(map[string]any{
			"email": email, "email_link_eligible": true, "email_key": *service.CanonicalIdentityKey(email),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	status, env, raw = h.request("member-token", http.MethodPost, "/api/admin/user/updateCurrent",
		`{"nickname":"Blocked","email":"taken@example.com"}`, nil)
	if status != http.StatusOK || env.Code == 0 || !strings.Contains(env.Message, "email already in use") {
		t.Fatalf("updateCurrent conflict status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var stored model.User
	if err := h.db.First(&stored, member.Id).Error; err != nil || stored.Email != "member@example.com" ||
		!stored.EmailLinkEligible || stored.EmailKey == nil || *stored.EmailKey != *service.CanonicalIdentityKey("member@example.com") {
		t.Fatalf("conflicting updateCurrent changed member = %+v err=%v", stored, err)
	}
	status, env, raw = h.request("member-token", http.MethodPost, "/api/admin/user/updateCurrent",
		`{"nickname":"Allowed","email":"other@example.com"}`, nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("updateCurrent other-org email status=%d code=%d raw=%s", status, env.Code, raw)
	}
	if err := h.db.First(&stored, member.Id).Error; err != nil || stored.Email != "other@example.com" ||
		stored.Nickname != "Allowed" || stored.EmailLinkEligible || stored.EmailKey != nil {
		t.Fatalf("updateCurrent stored = %+v err=%v", stored, err)
	}
}
