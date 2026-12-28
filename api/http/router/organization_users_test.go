package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func newOrgUsersRouterHarness(t *testing.T, enabled bool) *orgHarness {
	t.Helper()
	h := newOrgHarness(t, enabled)
	if err := h.db.AutoMigrate(&model.UserThird{}, &model.DeviceGroupGrant{}, &model.Oauth{}); err != nil {
		t.Fatalf("migrate organization user tables: %v", err)
	}
	return h
}

var orgUserMutationPaths = map[string]string{
	"create":    "/api/admin/org/users/create",
	"update":    "/api/admin/org/users/update",
	"status":    "/api/admin/org/users/status",
	"delete":    "/api/admin/org/users/delete",
	"changePwd": "/api/admin/org/users/changePwd",
}

type orgUserEnvelopeView struct {
	Id             uint   `json:"id"`
	Username       string `json:"username"`
	Email          string `json:"email"`
	Nickname       string `json:"nickname"`
	Avatar         string `json:"avatar"`
	GroupId        uint   `json:"group_id"`
	Role           string `json:"role"`
	OrganizationId uint   `json:"organization_id"`
	OrgRole        string `json:"org_role"`
	Status         int    `json:"status"`
}

func orgUserJSONUser(t *testing.T, env orgEnvelope) orgUserEnvelopeView {
	t.Helper()
	var u orgUserEnvelopeView
	if err := json.Unmarshal(env.Data, &u); err != nil {
		t.Fatalf("decode user envelope: %v (%s)", err, string(env.Data))
	}
	return u
}

func TestOrgUserRoutesFlagOff(t *testing.T) {
	h := newOrgUsersRouterHarness(t, false)
	org := h.createOrg("Alpha", 0)
	orgAdmin := h.createUser("org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdmin, "org-admin-token")
	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	cases := map[string]string{
		"create":    `{"username":"closed-create"}`,
		"update":    fmt.Sprintf(`{"id":%d,"email":"closed@example.com"}`, orgAdmin.Id),
		"status":    fmt.Sprintf(`{"id":%d,"status":2}`, orgAdmin.Id),
		"delete":    fmt.Sprintf(`{"id":%d}`, orgAdmin.Id),
		"changePwd": fmt.Sprintf(`{"id":%d,"password":"closed-pass"}`, orgAdmin.Id),
	}
	for name, path := range orgUserMutationPaths {
		status, _, raw := h.request("admin-token", http.MethodPost, path, cases[name], nil)
		if status != http.StatusNotFound {
			t.Fatalf("flag off %s status=%d raw=%s, want 404", name, status, raw)
		}
	}
	for _, path := range []string{"/api/admin/org/current", "/api/admin/org/users"} {
		status, _, raw := h.request("org-admin-token", http.MethodGet, path, "", nil)
		if status != http.StatusNotFound {
			t.Fatalf("flag off %s status=%d raw=%s, want 404", path, status, raw)
		}
	}
}

func TestOrgUserRoutesAccessTenancyInjectionAndIDOR(t *testing.T) {
	h := newOrgUsersRouterHarness(t, true)
	orgA := h.createOrg("Alpha", 0)
	orgB := h.createOrg("Beta", 0)
	disabledOrg := h.createOrg("Gamma", 0)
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
	unscoped := h.createUser("unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(unscoped, "unscoped-token")
	orgAdminB := h.createUser("org-admin-b", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminB, "org-admin-b-token")
	disabledOrgAdmin := h.createUser("disabled-org-admin", model.RoleSelfService, disabledOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(disabledOrgAdmin, "disabled-org-token")
	staffInOrg := h.createUser("staff-in-org", model.RoleAdmin, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	staffOperator := h.createUser("staff-operator-in-org", model.RoleOperator, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	staffAuditor := h.createUser("staff-auditor-in-org", model.RoleAuditor, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	targetUpdate := h.createUser("target-update", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	targetStatus := h.createUser("target-status", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	targetDelete := h.createUser("target-delete", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	targetPwd := h.createUser("target-pwd", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	targetB := h.createUser("target-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	validBodies := map[string]string{
		"create":    `{"username":"created-denied"}`,
		"update":    fmt.Sprintf(`{"id":%d,"email":"blocked@example.com"}`, targetUpdate.Id),
		"status":    fmt.Sprintf(`{"id":%d,"status":2}`, targetStatus.Id),
		"delete":    fmt.Sprintf(`{"id":%d}`, targetDelete.Id),
		"changePwd": fmt.Sprintf(`{"id":%d,"password":"blocked-pass"}`, targetPwd.Id),
	}
	for _, token := range []string{"member-a-token", "operator-token", "auditor-token", "unscoped-token", "disabled-org-token"} {
		for name, path := range orgUserMutationPaths {
			status, env, raw := h.request(token, http.MethodPost, path, validBodies[name], nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("%s %s token=%s status=%d code=%d raw=%s, want 403", http.MethodPost, name, token, status, env.Code, raw)
			}
		}
	}

	for name, path := range orgUserMutationPaths {
		for _, query := range []string{"", "?org_id=0", "?org_id=abc", "?org_id=999999", fmt.Sprintf("?org_id=%d", disabledOrg.Id)} {
			status, env, raw := h.request("admin-token", http.MethodPost, path+query, validBodies[name], nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("global admin bad selection %s%s status=%d code=%d raw=%s, want 403", name, query, status, env.Code, raw)
			}
		}
	}

	// Foreign and global-staff targets are indistinguishable from missing rows.
	idOrTargets := []struct {
		token   string
		query   string
		targets []uint
	}{
		{"org-admin-a-token", fmt.Sprintf("?org_id=%d", orgB.Id), []uint{targetB.Id, staffInOrg.Id, staffOperator.Id, staffAuditor.Id}},
		{"admin-token", fmt.Sprintf("?org_id=%d", orgA.Id), []uint{targetB.Id, staffInOrg.Id, staffOperator.Id, staffAuditor.Id}},
		{"org-admin-b-token", fmt.Sprintf("?org_id=%d", orgA.Id), []uint{targetUpdate.Id, targetStatus.Id, targetDelete.Id, targetPwd.Id}},
	}
	for _, tc := range idOrTargets {
		for _, target := range tc.targets {
			ops := []struct {
				name string
				body string
			}{
				{"update", fmt.Sprintf(`{"id":%d,"email":"idor@example.com"}`, target)},
				{"status", fmt.Sprintf(`{"id":%d,"status":2}`, target)},
				{"delete", fmt.Sprintf(`{"id":%d}`, target)},
				{"changePwd", fmt.Sprintf(`{"id":%d,"password":"idor-pass"}`, target)},
			}
			for _, op := range ops {
				status, env, raw := h.request(tc.token, http.MethodPost,
					orgUserMutationPaths[op.name]+tc.query, op.body,
					map[string]string{"org_id": fmt.Sprint(orgA.Id), "X-Organization-Id": fmt.Sprint(orgA.Id)})
				if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
					t.Fatalf("IDOR %s target=%d token=%s status=%d code=%d msg=%q raw=%s", op.name, target, tc.token, status, env.Code, env.Message, raw)
				}
			}
		}
	}

	// Organization-scoped injection cannot move a target or create into another organization.
	injectedCreate := h.mustOK("org-admin-a-token", http.MethodPost,
		orgUserMutationPaths["create"]+"?org_id="+fmt.Sprint(orgB.Id),
		fmt.Sprintf(`{"username":"injected-create","organization_id":%d,"org_id":%d,"email":"injected@example.com","password":"injected-pass"}`, orgB.Id, orgB.Id),
		map[string]string{"org_id": fmt.Sprint(orgB.Id), "X-Organization-Id": fmt.Sprint(orgB.Id)})
	created := orgUserJSONUser(t, injectedCreate)
	if created.Id == 0 || created.OrganizationId != orgA.Id || created.OrgRole != model.OrgRoleMember || created.Role != string(model.RoleSelfService) {
		t.Fatalf("injected create user = %+v", created)
	}
	if h.db.First(&model.User{}, "id = ? AND organization_id = ?", created.Id, orgA.Id).Error != nil {
		t.Fatal("injected create was not stored in actor organization")
	}
	var memberCountB int64
	if err := h.db.Model(&model.User{}).Where("organization_id = ? AND username = ?", orgB.Id, "injected-create").Count(&memberCountB).Error; err != nil || memberCountB != 0 {
		t.Fatalf("injected create leaked into org B: %d (%v)", memberCountB, err)
	}
	bCreated := orgUserJSONUser(t, h.mustOK("org-admin-b-token", http.MethodPost,
		orgUserMutationPaths["create"]+"?org_id="+fmt.Sprint(orgA.Id),
		fmt.Sprintf(`{"username":"b-created-with-injection","organization_id":%d,"org_id":%d}`, orgA.Id, orgA.Id),
		map[string]string{"org_id": fmt.Sprint(orgA.Id)}))
	if bCreated.OrganizationId != orgB.Id {
		t.Fatalf("org B injected create = %+v", bCreated)
	}

	h.mustOK("org-admin-a-token", http.MethodPost,
		orgUserMutationPaths["update"]+"?org_id="+fmt.Sprint(orgB.Id),
		fmt.Sprintf(`{"id":%d,"email":"updated@example.com","organization_id":%d,"org_id":%d}`, targetUpdate.Id, orgB.Id, orgB.Id),
		map[string]string{"org_id": fmt.Sprint(orgB.Id)})
	h.mustOK("org-admin-a-token", http.MethodPost,
		orgUserMutationPaths["status"]+"?org_id="+fmt.Sprint(orgB.Id),
		fmt.Sprintf(`{"id":%d,"status":2,"organization_id":%d}`, targetStatus.Id, orgB.Id),
		map[string]string{"org_id": fmt.Sprint(orgB.Id)})
	h.mustOK("org-admin-a-token", http.MethodPost,
		orgUserMutationPaths["delete"]+"?org_id="+fmt.Sprint(orgB.Id),
		fmt.Sprintf(`{"id":%d,"organization_id":%d}`, targetDelete.Id, orgB.Id),
		map[string]string{"org_id": fmt.Sprint(orgB.Id)})
	h.mustOK("org-admin-a-token", http.MethodPost,
		orgUserMutationPaths["changePwd"]+"?org_id="+fmt.Sprint(orgB.Id),
		fmt.Sprintf(`{"id":%d,"password":"reset-pass","organization_id":%d}`, targetPwd.Id, orgB.Id),
		map[string]string{"org_id": fmt.Sprint(orgB.Id)})
	var updated model.User
	if err := h.db.First(&updated, targetUpdate.Id).Error; err != nil || updated.Email != "updated@example.com" || updated.OrganizationId != orgA.Id {
		t.Fatalf("injected update target = %+v err=%v", updated, err)
	}
	var statusUser model.User
	if err := h.db.First(&statusUser, targetStatus.Id).Error; err != nil || statusUser.Status != model.COMMON_STATUS_DISABLED {
		t.Fatalf("injected status target = %+v err=%v", statusUser, err)
	}
	var deleteUser model.User
	if err := h.db.First(&deleteUser, targetDelete.Id).Error; err != nil || deleteUser.Status != model.COMMON_STATUS_DISABLED {
		t.Fatalf("injected delete target = %+v err=%v", deleteUser, err)
	}
	var pwdUser model.User
	if err := h.db.First(&pwdUser, targetPwd.Id).Error; err != nil {
		t.Fatal(err)
	}
	if ok, _, err := utils.VerifyPassword(pwdUser.Password, "reset-pass"); err != nil || !ok {
		t.Fatalf("injected password reset not stored: ok=%v err=%v", ok, err)
	}
	var foreignTarget model.User
	if err := h.db.First(&foreignTarget, targetB.Id).Error; err != nil || foreignTarget.Email != "" || foreignTarget.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("foreign target changed: %+v err=%v", foreignTarget, err)
	}
	h.mustOK("org-admin-a-token", http.MethodPost,
		orgUserMutationPaths["update"]+"?org_id="+fmt.Sprint(orgB.Id),
		fmt.Sprintf(`{"id":%d,"email":"self-injected@example.com","organization_id":%d}`, orgAdminA.Id, orgB.Id),
		map[string]string{"org_id": fmt.Sprint(orgB.Id)})
	var selfStored model.User
	if err := h.db.First(&selfStored, orgAdminA.Id).Error; err != nil ||
		selfStored.OrganizationId != orgA.Id || selfStored.OrgRole != model.OrgRoleAdmin ||
		selfStored.Email != "self-injected@example.com" {
		t.Fatalf("self organization injection changed account: %+v err=%v", selfStored, err)
	}

	// Global administrator selected-org scope works for all five mutations.
	selected := fmt.Sprintf("?org_id=%d", orgA.Id)
	globalCreated := orgUserJSONUser(t, h.mustOK("admin-token", http.MethodPost,
		orgUserMutationPaths["create"]+selected, `{"username":"global-create"}`, nil))
	if globalCreated.OrganizationId != orgA.Id {
		t.Fatalf("global selected create = %+v", globalCreated)
	}
	h.mustOK("admin-token", http.MethodPost, orgUserMutationPaths["update"]+selected,
		fmt.Sprintf(`{"id":%d,"nickname":"global-edit"}`, targetUpdate.Id), nil)
	h.mustOK("admin-token", http.MethodPost, orgUserMutationPaths["status"]+selected,
		fmt.Sprintf(`{"id":%d,"status":1}`, targetStatus.Id), nil)
	h.mustOK("admin-token", http.MethodPost, orgUserMutationPaths["delete"]+selected,
		fmt.Sprintf(`{"id":%d}`, targetDelete.Id), nil)
	h.mustOK("admin-token", http.MethodPost, orgUserMutationPaths["changePwd"]+selected,
		fmt.Sprintf(`{"id":%d,"password":"global-pass"}`, targetPwd.Id), nil)

	audits := h.auditRows(orgA.Id, model.ServerAuditActionOrganizationUserCreate)
	if len(audits) < 2 {
		t.Fatalf("create audit rows = %d, want at least 2", len(audits))
	}
	for _, row := range audits {
		for _, secret := range []string{"injected-create", "injected@example.com", "injected-pass", "global-create"} {
			if strings.Contains(row.Context, secret) {
				t.Fatalf("audit context leaked %q: %s", secret, row.Context)
			}
		}
	}
}

func TestOrgUserRoutesEscalationValidationAndLastAdmin(t *testing.T) {
	h := newOrgUsersRouterHarness(t, true)
	org := h.createOrg("Alpha", 0)
	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	orgAdmin := h.createUser("org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdmin, "org-admin-token")
	member := h.createUser("member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	staff := h.createUser("staff", model.RoleAdmin, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	foreignOrg := h.createOrg("Beta", 0)
	foreignGroup := &model.Group{Name: "Foreign", OrganizationId: foreignOrg.Id, Type: model.GroupTypeShare}
	globalGroup := &model.Group{Name: "Global", OrganizationId: 0, Type: 3}
	ownGroup := &model.Group{Name: "Own", OrganizationId: org.Id, Type: model.GroupTypeShare}
	for _, group := range []*model.Group{foreignGroup, globalGroup, ownGroup} {
		if err := h.db.Create(group).Error; err != nil {
			t.Fatal(err)
		}
	}

	expectCode := func(token, name, body string, want int) orgEnvelope {
		t.Helper()
		path := orgUserMutationPaths[name]
		if token == "admin-token" {
			path += fmt.Sprintf("?org_id=%d", org.Id)
		}
		status, env, raw := h.request(token, http.MethodPost, path, body, nil)
		if status != http.StatusOK || env.Code != want {
			t.Fatalf("%s %s status=%d code=%d msg=%q raw=%s, want %d", name, body, status, env.Code, env.Message, raw, want)
		}
		return env
	}
	for _, role := range []string{"admin", "operator", "auditor", "owner"} {
		body := fmt.Sprintf(`{"username":"role-%s","role":%q}`, role, role)
		env := expectCode("admin-token", "create", body, 101)
		if strings.Contains(env.Message, role) || env.Message != "global roles cannot be assigned here" {
			t.Fatalf("role injection message = %q", env.Message)
		}
		if h.db.First(&model.User{}, "username = ?", "role-"+role).Error == nil {
			t.Fatalf("role injection created %s", role)
		}
	}
	for _, body := range []string{
		`{"username":"a"}`,
		`{"username":"bad-status","status":3}`,
		`{"username":"bad-role","org_role":"owner"}`,
		`{"username":"bad-pass","password":"abc"}`,
		fmt.Sprintf(`{"username":"foreign-group","group_id":%d}`, foreignGroup.Id),
		fmt.Sprintf(`{"username":"global-group","group_id":%d}`, globalGroup.Id),
	} {
		expectCode("admin-token", "create", body, 101)
	}
	expectCode("admin-token", "create", fmt.Sprintf(`{"username":"own-group","group_id":%d}`, ownGroup.Id), 0)
	expectCode("admin-token", "update", fmt.Sprintf(`{"id":%d,"group_id":%d}`, member.Id, ownGroup.Id), 0)
	var grouped model.User
	if err := h.db.First(&grouped, member.Id).Error; err != nil || grouped.GroupId != ownGroup.Id {
		t.Fatalf("own group update = %+v err=%v", grouped, err)
	}
	for _, role := range []string{"admin", "operator", "auditor", "owner"} {
		expectCode("admin-token", "update", fmt.Sprintf(`{"id":%d,"role":%q}`, member.Id, role), 101)
	}

	for _, body := range []string{
		fmt.Sprintf(`{"id":%d}`, member.Id),
		fmt.Sprintf(`{"id":%d,"status":2}`, member.Id),
		fmt.Sprintf(`{"id":%d,"role":"admin"}`, member.Id),
		fmt.Sprintf(`{"id":%d,"group_id":%d}`, member.Id, foreignGroup.Id),
		fmt.Sprintf(`{"id":%d,"group_id":%d}`, member.Id, globalGroup.Id),
		fmt.Sprintf(`{"id":%d,"org_role":"owner"}`, member.Id),
	} {
		expectCode("admin-token", "update", body, 101)
	}
	expectCode("org-admin-token", "update", fmt.Sprintf(`{"id":%d,"org_role":"org_member"}`, orgAdmin.Id), 101)
	expectCode("org-admin-token", "status", fmt.Sprintf(`{"id":%d,"status":2}`, orgAdmin.Id), 101)
	expectCode("org-admin-token", "delete", fmt.Sprintf(`{"id":%d}`, orgAdmin.Id), 101)
	expectCode("org-admin-token", "delete", fmt.Sprintf(`{"id":%d,"permanent":true}`, orgAdmin.Id), 101)
	for _, target := range []uint{orgAdmin.Id} {
		expectCode("admin-token", "update", fmt.Sprintf(`{"id":%d,"org_role":"org_member"}`, target), 101)
		expectCode("admin-token", "status", fmt.Sprintf(`{"id":%d,"status":2}`, target), 101)
		expectCode("admin-token", "delete", fmt.Sprintf(`{"id":%d}`, target), 101)
		expectCode("admin-token", "delete", fmt.Sprintf(`{"id":%d,"permanent":true}`, target), 101)
	}
	env := expectCode("admin-token", "update", fmt.Sprintf(`{"id":%d,"org_role":"org_member"}`, orgAdmin.Id), 101)
	if !strings.Contains(env.Message, "last active organization administrator") {
		t.Fatalf("last-admin message = %q", env.Message)
	}
	for name, body := range map[string]string{
		"update":    fmt.Sprintf(`{"id":%d,"email":"blocked@example.com"}`, staff.Id),
		"status":    fmt.Sprintf(`{"id":%d,"status":2}`, staff.Id),
		"delete":    fmt.Sprintf(`{"id":%d}`, staff.Id),
		"changePwd": fmt.Sprintf(`{"id":%d,"password":"blocked-pass"}`, staff.Id),
	} {
		env := expectCode("admin-token", name, body, 101)
		if env.Message != "Item not found" {
			t.Fatalf("global staff target %s message = %q", name, env.Message)
		}
	}

	// Promoting a second active administrator allows the original to be demoted.
	expectCode("admin-token", "update", fmt.Sprintf(`{"id":%d,"org_role":"org_admin"}`, member.Id), 0)
	expectCode("admin-token", "update", fmt.Sprintf(`{"id":%d,"org_role":"org_member"}`, orgAdmin.Id), 0)
	var promoted model.User
	if err := h.db.First(&promoted, member.Id).Error; err != nil || promoted.OrgRole != model.OrgRoleAdmin {
		t.Fatalf("promoted member = %+v err=%v", promoted, err)
	}
	var demoted model.User
	if err := h.db.First(&demoted, orgAdmin.Id).Error; err != nil || demoted.OrgRole != model.OrgRoleMember {
		t.Fatalf("demoted admin = %+v err=%v", demoted, err)
	}
}

func TestOrgUserRoutesSeatQuotaFeatureAndExpiry(t *testing.T) {
	t.Run("seat limit and bounded errors", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		org := h.createOrg("Seat Org", 1)
		admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		h.grantToken(admin, "admin-token")
		selected := fmt.Sprintf("?org_id=%d", org.Id)
		first := orgUserJSONUser(t, h.mustOK("admin-token", http.MethodPost, orgUserMutationPaths["create"]+selected, `{"username":"seat-one"}`, nil))
		if first.OrganizationId != org.Id {
			t.Fatalf("seat first user = %+v", first)
		}
		status, env, raw := h.request("admin-token", http.MethodPost, orgUserMutationPaths["create"]+selected, `{"username":"seat-two"}`, nil)
		if status != http.StatusOK || env.Code != 409 || env.Message != "organization seat limit exceeded" {
			t.Fatalf("seat limit response status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
		}
		if strings.Contains(env.Message, "(") || strings.Contains(env.Message, "Alpha") {
			t.Fatalf("seat error leaked usage/tenant: %q", env.Message)
		}
		if h.db.First(&model.User{}, "username = ?", "seat-two").Error == nil {
			t.Fatal("over-seat user stored")
		}
		disabled := orgUserJSONUser(t, h.mustOK("admin-token", http.MethodPost, orgUserMutationPaths["create"]+selected,
			`{"username":"seat-disabled","status":2}`, nil))
		status, env, _ = h.request("admin-token", http.MethodPost, orgUserMutationPaths["status"]+selected,
			fmt.Sprintf(`{"id":%d,"status":1}`, disabled.Id), nil)
		if status != http.StatusOK || env.Code != 409 || env.Message != "organization seat limit exceeded" {
			t.Fatalf("enable over seat code=%d msg=%q", env.Code, env.Message)
		}
		h.mustOK("admin-token", http.MethodPost, orgUserMutationPaths["delete"]+selected,
			fmt.Sprintf(`{"id":%d}`, first.Id), nil)
		replacement := orgUserJSONUser(t, h.mustOK("admin-token", http.MethodPost, orgUserMutationPaths["create"]+selected,
			`{"username":"seat-after-delete"}`, nil))
		if replacement.OrganizationId != org.Id {
			t.Fatalf("seat after delete = %+v", replacement)
		}
	})

	t.Run("database failure is generic", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		org := h.createOrg("DB Error Org", 0)
		admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		h.grantToken(admin, "admin-token")
		if err := h.db.Migrator().DropTable(&model.ServerAudit{}); err != nil {
			t.Fatal(err)
		}
		status, env, raw := h.request("admin-token", http.MethodPost,
			orgUserMutationPaths["create"]+fmt.Sprintf("?org_id=%d", org.Id), `{"username":"db-error"}`, nil)
		if status != http.StatusInternalServerError || env.Code != 500 ||
			env.Message != "organization user operation failed" {
			t.Fatalf("db failure response status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
		}
		if strings.Contains(raw, "server_audits") || strings.Contains(raw, "audit") || strings.Contains(raw, "database") {
			t.Fatalf("db failure response leaked internals: %s", raw)
		}
		if h.db.First(&model.User{}, "username = ?", "db-error").Error == nil {
			t.Fatal("db-failed create left a user")
		}
	})

	t.Run("global users quota bounded error", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		org := h.createOrg("Quota Org", 0)
		admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		h.grantToken(admin, "admin-token")
		h.createUser("existing-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		h.createUser("existing-disabled", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
		var count int64
		if err := h.db.Model(&model.User{}).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
			Version:       service.LicenseArtifactVersion,
			LicenseId:     "org-user-quota-license",
			Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "quota-install"},
			Features:      []string{model.LicenseFeatureMultiUser},
			Quotas:        map[string]uint64{model.LicenseQuotaUsers: uint64(count)},
			IssuedAt:      now.Add(-time.Hour).Unix(),
			NotBefore:     now.Add(-time.Hour).Unix(),
			ExpiresAt:     now.Add(24 * time.Hour).Unix(),
			PolicyVersion: "2026.1",
		})
		if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		status, env, raw := h.request("admin-token", http.MethodPost,
			orgUserMutationPaths["create"]+fmt.Sprintf("?org_id=%d", org.Id), `{"username":"over-global-quota"}`, nil)
		if status != http.StatusOK || env.Code != 409 || env.Message != "user quota exceeded" {
			t.Fatalf("global quota response status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
		}
		if strings.Contains(env.Message, "(") || strings.Contains(env.Message, "/") {
			t.Fatalf("global quota message leaked counts: %q", env.Message)
		}
		if h.db.First(&model.User{}, "username = ?", "over-global-quota").Error == nil {
			t.Fatal("over-global-quota user stored")
		}
	})

	t.Run("multi_user feature gate mutations not read", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		org := h.createOrg("Feature Org", 0)
		orgAdmin := h.createUser("org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		h.grantToken(orgAdmin, "org-admin-token")
		member := h.createUser("member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		h.mustOK("org-admin-token", http.MethodGet, "/api/admin/org/users", "", nil)
		for name, body := range map[string]string{
			"create":    `{"username":"feature-denied"}`,
			"update":    fmt.Sprintf(`{"id":%d,"email":"feature@example.com"}`, member.Id),
			"status":    fmt.Sprintf(`{"id":%d,"status":2}`, member.Id),
			"delete":    fmt.Sprintf(`{"id":%d}`, member.Id),
			"changePwd": fmt.Sprintf(`{"id":%d,"password":"feature-pass"}`, member.Id),
		} {
			status, env, raw := h.request("org-admin-token", http.MethodPost, orgUserMutationPaths[name], body, nil)
			if status != http.StatusOK || env.Code != 402 || env.Message != "feature not included in the current license" {
				t.Fatalf("feature gate %s status=%d code=%d msg=%q raw=%s", name, status, env.Code, env.Message, raw)
			}
		}
		var stored model.User
		if err := h.db.First(&stored, member.Id).Error; err != nil || stored.Email != "" || stored.Status != model.COMMON_STATUS_ENABLE {
			t.Fatalf("feature-gated mutation changed member: %+v err=%v", stored, err)
		}
	})

	t.Run("expired license rejects mutations and preserves reads sessions", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		org := h.createOrg("Expired Org", 0)
		orgAdmin := h.createUser("org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		h.grantToken(orgAdmin, "org-admin-token")
		target := h.createUser("target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		h.grantToken(target, "target-token")
		other := h.createUser("other", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		h.grantToken(other, "other-token")
		now := time.Now()
		applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
			Version:       service.LicenseArtifactVersion,
			LicenseId:     "expired-license",
			Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "expired-install"},
			Features:      model.LicenseFeatureIDs(),
			Quotas:        map[string]uint64{},
			IssuedAt:      now.Add(-60 * 24 * time.Hour).Unix(),
			NotBefore:     now.Add(-60 * 24 * time.Hour).Unix(),
			ExpiresAt:     now.Add(-20 * 24 * time.Hour).Unix(),
			PolicyVersion: "2026.1",
		})
		if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		var usersBefore, tokensBefore, auditsBefore int64
		if err := h.db.Model(&model.User{}).Count(&usersBefore).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.db.Model(&model.UserToken{}).Count(&tokensBefore).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.db.Model(&model.ServerAudit{}).Count(&auditsBefore).Error; err != nil {
			t.Fatal(err)
		}
		expiredBodies := map[string]string{
			"create":    `{"username":"expired-http"}`,
			"update":    fmt.Sprintf(`{"id":%d,"email":"expired@example.com"}`, target.Id),
			"status":    fmt.Sprintf(`{"id":%d,"status":2}`, target.Id),
			"delete":    fmt.Sprintf(`{"id":%d}`, target.Id),
			"changePwd": fmt.Sprintf(`{"id":%d,"password":"expired-pass"}`, target.Id),
		}
		for name, body := range expiredBodies {
			status, env, raw := h.request("org-admin-token", http.MethodPost, orgUserMutationPaths[name], body, nil)
			if status != http.StatusOK || env.Code != 402 || env.Message != "license expired" {
				t.Fatalf("expired %s status=%d code=%d msg=%q raw=%s, want 402 license expired", name, status, env.Code, env.Message, raw)
			}
		}
		var usersAfter, tokensAfter, auditsAfter int64
		_ = h.db.Model(&model.User{}).Count(&usersAfter)
		_ = h.db.Model(&model.UserToken{}).Count(&tokensAfter)
		_ = h.db.Model(&model.ServerAudit{}).Count(&auditsAfter)
		if usersAfter != usersBefore || tokensAfter != tokensBefore || auditsAfter != auditsBefore {
			t.Fatalf("expired mutations changed state users %d->%d tokens %d->%d audits %d->%d",
				usersBefore, usersAfter, tokensBefore, tokensAfter, auditsBefore, auditsAfter)
		}
		h.mustOK("org-admin-token", http.MethodGet, "/api/admin/org/users", "", nil)
		var stored model.User
		if err := h.db.First(&stored, target.Id).Error; err != nil || stored.Email != "" || stored.Status != model.COMMON_STATUS_ENABLE {
			t.Fatalf("expired target changed: %+v err=%v", stored, err)
		}
		licenseStatus := h.mustOK("org-admin-token", http.MethodGet, "/api/admin/org/license", "", nil)
		var projected service.OrgLicenseStatus
		if err := json.Unmarshal(licenseStatus.Data, &projected); err != nil || projected.State != model.LicenseStateExpired {
			t.Fatalf("expired license projection = %+v err=%v", projected, err)
		}
	})

	t.Run("profile off allows mutations with expired stored license", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		org := h.createOrg("Profile Off Org", 0)
		orgAdmin := h.createUser("org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		h.grantToken(orgAdmin, "org-admin-token")
		now := time.Now()
		applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
			Version:       service.LicenseArtifactVersion,
			LicenseId:     "profile-off-expired-license",
			Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "profile-off-install"},
			Features:      model.LicenseFeatureIDs(),
			Quotas:        map[string]uint64{},
			IssuedAt:      now.Add(-60 * 24 * time.Hour).Unix(),
			NotBefore:     now.Add(-60 * 24 * time.Hour).Unix(),
			ExpiresAt:     now.Add(-20 * 24 * time.Hour).Unix(),
			PolicyVersion: "2026.1",
		})
		if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileOff, true); err != nil {
			t.Fatal(err)
		}
		ent := service.AllService.LicenseService.Entitlements()
		if ent.Enforced || ent.State != model.LicenseStateExpired {
			t.Fatalf("profile off entitlements = %+v, want unenforced expired", ent)
		}
		created := orgUserJSONUser(t, h.mustOK("org-admin-token", http.MethodPost,
			orgUserMutationPaths["create"], `{"username":"profile-off-http"}`, nil))
		h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["update"],
			fmt.Sprintf(`{"id":%d,"email":"profile-off@example.com"}`, created.Id), nil)
		h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["changePwd"],
			fmt.Sprintf(`{"id":%d,"password":"profile-off-pass"}`, created.Id), nil)
		h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["status"],
			fmt.Sprintf(`{"id":%d,"status":2}`, created.Id), nil)
		h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["delete"],
			fmt.Sprintf(`{"id":%d}`, created.Id), nil)
		var stored model.User
		if err := h.db.First(&stored, created.Id).Error; err != nil ||
			stored.Status != model.COMMON_STATUS_DISABLED || stored.Email != "profile-off@example.com" {
			t.Fatalf("profile off stored user = %+v err=%v", stored, err)
		}
		if ok, _, err := utils.VerifyPassword(stored.Password, "profile-off-pass"); err != nil || !ok {
			t.Fatalf("profile off password not stored: ok=%v err=%v", ok, err)
		}
		licenseStatus := h.mustOK("org-admin-token", http.MethodGet, "/api/admin/org/license", "", nil)
		var projected service.OrgLicenseStatus
		if err := json.Unmarshal(licenseStatus.Data, &projected); err != nil ||
			projected.State != model.LicenseStateExpired || projected.Enforced {
			t.Fatalf("profile off license projection = %+v err=%v", projected, err)
		}
	})

	t.Run("expired between feature precheck and transaction maps license_expired", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		org := h.createOrg("Stale Cache Org", 0)
		orgAdmin := h.createUser("org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		h.grantToken(orgAdmin, "org-admin-token")
		now := time.Now()
		applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
			Version:       service.LicenseArtifactVersion,
			LicenseId:     "stale-cache-license",
			Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "stale-install"},
			Features:      model.LicenseFeatureIDs(),
			Quotas:        map[string]uint64{},
			IssuedAt:      now.Add(-48 * time.Hour).Unix(),
			NotBefore:     now.Add(-48 * time.Hour).Unix(),
			ExpiresAt:     now.Add(24 * time.Hour).Unix(),
			PolicyVersion: "2026.1",
		})
		if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		// Warm the cached entitlement snapshot for the feature guard, then
		// expire the persisted license without invalidating that cache.
		h.mustOK("org-admin-token", http.MethodGet, "/api/admin/org/license", "", nil)
		if err := h.db.Model(&model.License{}).Where("id > 0").Updates(map[string]any{
			"issued_at":  now.Add(-60 * 24 * time.Hour).Unix(),
			"not_before": now.Add(-60 * 24 * time.Hour).Unix(),
			"expires_at": now.Add(-20 * 24 * time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
		status, env, raw := h.request("org-admin-token", http.MethodPost, orgUserMutationPaths["create"],
			`{"username":"tx-expired"}`, nil)
		if status != http.StatusOK || env.Code != 402 || env.Message != "license expired" {
			t.Fatalf("transaction expiry response status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
		}
		if h.db.First(&model.User{}, "username = ?", "tx-expired").Error == nil {
			t.Fatal("transaction expiry created a user")
		}
	})

	t.Run("grace license still allows mutations", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		org := h.createOrg("Grace Org", 0)
		orgAdmin := h.createUser("org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		h.grantToken(orgAdmin, "org-admin-token")
		target := h.createUser("target", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		targetPwd := h.createUser("target-pwd", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		now := time.Now()
		applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
			Version:       service.LicenseArtifactVersion,
			LicenseId:     "grace-license",
			Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "grace-install"},
			Features:      model.LicenseFeatureIDs(),
			Quotas:        map[string]uint64{},
			IssuedAt:      now.Add(-48 * time.Hour).Unix(),
			NotBefore:     now.Add(-48 * time.Hour).Unix(),
			ExpiresAt:     now.Add(-time.Hour).Unix(),
			PolicyVersion: "2026.1",
		})
		if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		created := orgUserJSONUser(t, h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["create"], `{"username":"grace-http"}`, nil))
		h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["update"],
			fmt.Sprintf(`{"id":%d,"email":"grace@example.com"}`, target.Id), nil)
		h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["status"],
			fmt.Sprintf(`{"id":%d,"status":2}`, target.Id), nil)
		h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["changePwd"],
			fmt.Sprintf(`{"id":%d,"password":"grace-pass"}`, targetPwd.Id), nil)
		h.mustOK("org-admin-token", http.MethodPost, orgUserMutationPaths["delete"],
			fmt.Sprintf(`{"id":%d}`, target.Id), nil)
		if created.OrganizationId != org.Id {
			t.Fatalf("grace create = %+v", created)
		}
	})
}

func TestLegacyUserCreateOrganizationRoute(t *testing.T) {
	h := newOrgStage4Harness(t, true)
	orgA := h.createOrg("Legacy Route A", 0)
	orgB := h.createOrg("Legacy Route B", 1)
	_, groupB := h.orgGroups(orgB.Id)
	admin := h.createUser("legacy-route-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "legacy-route-admin-token")
	body := fmt.Sprintf(`{"username":"legacy-route-member","email":"legacy-route@example.com","nickname":"Legacy","group_id":%d,"role":"self-service","status":1,"password":"legacy-pass","organization_id":%d,"org_role":"org_admin"}`, groupB.Id, orgA.Id)
	h.mustOK("legacy-route-admin-token", http.MethodPost, "/api/admin/user/create", body, nil)
	var stored model.User
	if err := h.db.First(&stored, "username = ?", "legacy-route-member").Error; err != nil {
		t.Fatal(err)
	}
	if stored.OrganizationId != orgB.Id || stored.OrgRole != model.OrgRoleMember || stored.Role != model.RoleSelfService ||
		stored.GroupId != groupB.Id || stored.Email != "legacy-route@example.com" || stored.Nickname != "Legacy" {
		t.Fatalf("legacy route member = %+v", stored)
	}
	h.grantToken(&stored, "legacy-route-member-token")
	h.mustOK("legacy-route-member-token", http.MethodGet, "/api/admin/user/current", "", nil)
	status, raw, _ := h.callNative(h.nativeToken(&stored), http.MethodGet, "/api/users?page=1&pageSize=10", "", nil)
	if status != http.StatusOK || !nativeDataNames(t, raw)["legacy-route-member"] {
		t.Fatalf("legacy route native admission status=%d raw=%s", status, raw)
	}
	staffBody := fmt.Sprintf(`{"username":"legacy-route-staff","group_id":%d,"role":"admin","status":1,"organization_id":%d,"org_role":"org_admin"}`, groupB.Id, orgB.Id)
	h.mustOK("legacy-route-admin-token", http.MethodPost, "/api/admin/user/create", staffBody, nil)
	var staff model.User
	if err := h.db.First(&staff, "username = ?", "legacy-route-staff").Error; err != nil {
		t.Fatal(err)
	}
	if staff.Role != model.RoleAdmin || staff.OrganizationId != 0 || staff.OrgRole != "" || staff.GroupId != groupB.Id {
		t.Fatalf("legacy route staff = %+v", staff)
	}
	globalGroup := &model.Group{Name: "Legacy Route Global", OrganizationId: 0, Type: 3}
	if err := h.db.Create(globalGroup).Error; err != nil {
		t.Fatal(err)
	}
	status, env, raw := h.request("legacy-route-admin-token", http.MethodPost, "/api/admin/user/create",
		fmt.Sprintf(`{"username":"legacy-route-bad","group_id":%d,"status":1}`, globalGroup.Id), nil)
	if status != http.StatusOK || env.Code != 101 || env.Message != "group must belong to the organization" ||
		h.db.First(&model.User{}, "username = ?", "legacy-route-bad").Error == nil {
		t.Fatalf("legacy route org-zero group status=%d env=%+v raw=%s", status, env, raw)
	}
}

func TestOrgUserRegisterRouteFlagOnOffAndQuotaEnvelope(t *testing.T) {
	validRegister := `{"username":"public-user","email":"public@example.com","password":"public-pass","confirm_password":"public-pass"}`
	t.Run("flag on closes public registration", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		global.Config.App.Register = true
		status, env, raw := h.request("", http.MethodPost, "/api/admin/user/register", validRegister, nil)
		if status != http.StatusOK || env.Code == 0 {
			t.Fatalf("flag-on register status=%d code=%d raw=%s, want closed failure", status, env.Code, raw)
		}
		if !strings.Contains(env.Message, "RegisterClosed") && !strings.Contains(strings.ToLower(env.Message), "register") {
			t.Fatalf("flag-on register message = %q, want RegisterClosed", env.Message)
		}
		if h.db.First(&model.User{}, "username = ?", "public-user").Error == nil {
			t.Fatal("flag-on register created a user")
		}
	})
	t.Run("flag off preserves public registration", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, false)
		global.ApiInitValidator()
		global.Config.App.Register = true
		status, env, raw := h.request("", http.MethodPost, "/api/admin/user/register", validRegister, nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("flag-off register status=%d code=%d raw=%s, want success", status, env.Code, raw)
		}
		var stored model.User
		if err := h.db.First(&stored, "username = ?", "public-user").Error; err != nil {
			t.Fatalf("flag-off register user missing: %v", err)
		}
		if stored.OrganizationId != 0 || stored.OrgRole != "" {
			t.Fatalf("flag-off register attributed user = %+v", stored)
		}
	})
	t.Run("flag off surfaces quota entitlement envelope", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, false)
		global.ApiInitValidator()
		global.Config.App.Register = true
		h.createUser("existing-user", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		var count int64
		if err := h.db.Model(&model.User{}).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		global.Config.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(count)}
		if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		status, env, raw := h.request("", http.MethodPost, "/api/admin/user/register",
			`{"username":"quota-public","email":"q@example.com","password":"quota-pass","confirm_password":"quota-pass"}`, nil)
		if status != http.StatusOK || env.Code != 409 {
			t.Fatalf("quota register status=%d code=%d raw=%s, want 409", status, env.Code, raw)
		}
		if h.db.First(&model.User{}, "username = ?", "quota-public").Error == nil {
			t.Fatal("quota register created a user")
		}
	})
}
