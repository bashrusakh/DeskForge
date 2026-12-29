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

func TestAdminUserEmailUpdateFlagOn(t *testing.T) {
	h := newOrgUsersRouterHarness(t, true)
	global.ApiInitValidator()
	org := h.createOrg("Email Org", 0)
	member := h.createUser("email-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	if err := h.db.Model(member).Updates(map[string]any{"email": "member@example.com", "nickname": "Before"}).Error; err != nil {
		t.Fatal(err)
	}
	h.grantToken(member, "member-token")
	admin := h.createUser("email-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")

	status, env, raw := h.request("member-token", http.MethodPost, "/api/admin/user/updateCurrent",
		`{"nickname":"Changed","email":"changed@example.com"}`, nil)
	if status != http.StatusOK || env.Code == 0 || !strings.Contains(env.Message, service.ErrSelfServiceEmailChangeDisabled.Error()) {
		t.Fatalf("flag-on self-service email change status=%d env=%+v raw=%s", status, env, raw)
	}
	var stored model.User
	if err := h.db.First(&stored, member.Id).Error; err != nil || stored.Email != "member@example.com" || stored.Nickname != "Before" {
		t.Fatalf("flag-on rejected email change stored=%+v err=%v", stored, err)
	}
	h.mustOK("member-token", http.MethodPost, "/api/admin/user/updateCurrent",
		`{"nickname":"Updated","email":"member@example.com"}`, nil)
	if err := h.db.First(&stored, member.Id).Error; err != nil || stored.Email != "member@example.com" || stored.Nickname != "Updated" {
		t.Fatalf("flag-on nickname update stored=%+v err=%v", stored, err)
	}

	adminBody := fmt.Sprintf(`{"id":%d,"username":"email-member","email":"admin-changed@example.com","nickname":"Admin Changed","group_id":1,"status":1}`, member.Id)
	h.mustOK("admin-token", http.MethodPost, "/api/admin/user/update", adminBody, nil)
	if err := h.db.First(&stored, member.Id).Error; err != nil || stored.Email != "admin-changed@example.com" || stored.Nickname != "Admin Changed" {
		t.Fatalf("flag-on admin email update stored=%+v err=%v", stored, err)
	}
}

func TestAdminUserEmailUpdateFlagOnPaddedStoredEmail(t *testing.T) {
	h := newOrgUsersRouterHarness(t, true)
	global.ApiInitValidator()
	org := h.createOrg("Padded Email Org", 0)
	member := h.createUser("padded-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	if err := h.db.Model(member).Updates(map[string]any{"email": " current@example.com ", "nickname": "Before"}).Error; err != nil {
		t.Fatal(err)
	}
	h.grantToken(member, "padded-token")

	h.mustOK("padded-token", http.MethodPost, "/api/admin/user/updateCurrent",
		`{"nickname":"After","email":"current@example.com"}`, nil)
	var stored model.User
	if err := h.db.First(&stored, member.Id).Error; err != nil ||
		stored.Email != " current@example.com " || stored.Nickname != "After" {
		t.Fatalf("flag-on padded stored email update stored=%+v err=%v", stored, err)
	}

	status, env, raw := h.request("padded-token", http.MethodPost, "/api/admin/user/updateCurrent",
		`{"nickname":"Changed","email":"different@example.com"}`, nil)
	if status != http.StatusOK || env.Code == 0 || !strings.Contains(env.Message, service.ErrSelfServiceEmailChangeDisabled.Error()) {
		t.Fatalf("flag-on padded stored different email status=%d env=%+v raw=%s", status, env, raw)
	}
	if err := h.db.First(&stored, member.Id).Error; err != nil ||
		stored.Email != " current@example.com " || stored.Nickname != "After" {
		t.Fatalf("flag-on padded stored rejected email stored=%+v err=%v", stored, err)
	}
}

func TestAdminUserEmailUpdateFlagOff(t *testing.T) {
	h := newOrgUsersRouterHarness(t, false)
	global.ApiInitValidator()
	legacy := h.createUser("legacy-member", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	if err := h.db.Model(legacy).Updates(map[string]any{"email": "legacy@example.com", "nickname": "Before"}).Error; err != nil {
		t.Fatal(err)
	}
	h.grantToken(legacy, "legacy-token")

	h.mustOK("legacy-token", http.MethodPost, "/api/admin/user/updateCurrent",
		`{"nickname":"Legacy Updated","email":"legacy-new@example.com"}`, nil)
	var stored model.User
	if err := h.db.First(&stored, legacy.Id).Error; err != nil ||
		stored.Email != "legacy-new@example.com" || stored.Nickname != "Legacy Updated" {
		t.Fatalf("flag-off updateCurrent stored=%+v err=%v", stored, err)
	}
}
