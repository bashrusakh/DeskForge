package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func orgExpiryApplyLicense(t *testing.T, state string) {
	t.Helper()
	now := time.Now().UTC()
	payload := model.LicensePayload{
		Version:       service.LicenseArtifactVersion,
		LicenseId:     "s6-http-expiry-" + state,
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "s6-http-expiry-install"},
		Features:      model.LicenseFeatureIDs(),
		Quotas:        map[string]uint64{},
		PolicyVersion: "2026.1",
	}
	switch state {
	case "valid":
		payload.IssuedAt = now.Add(-48 * time.Hour).Unix()
		payload.NotBefore = now.Add(-48 * time.Hour).Unix()
		payload.ExpiresAt = now.Add(24 * time.Hour).Unix()
	case "grace":
		payload.IssuedAt = now.Add(-48 * time.Hour).Unix()
		payload.NotBefore = now.Add(-48 * time.Hour).Unix()
		payload.ExpiresAt = now.Add(-time.Hour).Unix()
	case "expired", "profile_off":
		payload.IssuedAt = now.Add(-60 * 24 * time.Hour).Unix()
		payload.NotBefore = now.Add(-60 * 24 * time.Hour).Unix()
		payload.ExpiresAt = now.Add(-20 * 24 * time.Hour).Unix()
	default:
		t.Fatalf("unknown license state %q", state)
	}
	applyTestLicense(t, service.AllService.LicenseService, payload)
	profile := model.LicenseProfileSelfHosted
	if state == "profile_off" {
		profile = model.LicenseProfileOff
	}
	if err := service.AllService.LicenseService.SetProfile(profile, true); err != nil {
		t.Fatalf("set license profile %q: %v", profile, err)
	}
}

func orgExpirySetPassword(t *testing.T, h *p4Harness, u *model.User, password string) {
	t.Helper()
	hash, err := utils.EncryptPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	stage5SetPassword(t, h.orgHarness, u, hash)
}

func orgExpiryInstallFakeLifecycle(t *testing.T, h *p4Harness) *p6RouterLifecycle {
	t.Helper()
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake
	return fake
}

type orgExpiryReadRoute struct {
	path  string
	gated bool
}

func orgExpiryReadRoutes(h *p4Harness) []orgExpiryReadRoute {
	return []orgExpiryReadRoute{
		{"/api/admin/org/current", false},
		{"/api/admin/org/license", false},
		{"/api/admin/org/dashboard", false},
		{"/api/admin/org/users", false},
		{fmt.Sprintf("/api/admin/org/users/detail/%d", h.memberA.Id), false},
		{"/api/admin/org/group/list?page=1&page_size=100", true},
		{"/api/admin/org/device_group/list?page=1&page_size=100", true},
		{fmt.Sprintf("/api/admin/org/device_group/detail/%d", h.deviceGroupA.Id), true},
		{"/api/admin/org/peer/list?page=1&page_size=100", false},
		{fmt.Sprintf("/api/admin/org/peer/detail/%d", h.peerA.RowId), false},
		{"/api/admin/org/login_log/list?page=1&page_size=100", false},
		{"/api/admin/org/audit_conn/list?page=1&page_size=100", true},
		{"/api/admin/org/audit_file/list?page=1&page_size=100", true},
		{"/api/admin/org/server_audit/list?page=1&page_size=100", false},
	}
}

func orgExpiryAuditCount(t *testing.T, h *p4Harness, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := h.db.Model(&model.ServerAudit{}).Where(query, args...).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func orgExpiryTotalAudits(t *testing.T, h *p4Harness) int64 {
	t.Helper()
	var count int64
	if err := h.db.Model(&model.ServerAudit{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func orgExpiryRowCount(t *testing.T, h *p4Harness, value any, query string, args ...any) int64 {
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

type orgExpiryMutationFixture struct {
	updateTarget    *model.User
	statusTarget    *model.User
	deleteTarget    *model.User
	pwdTarget       *model.User
	assignPeer      *model.Peer
	updateGroup     *model.DeviceGroup
	deleteGroup     *model.DeviceGroup
	requests        []orgExpiryMutationRequest
	featureRequests []orgExpiryMutationRequest
	createdUser     string
	createdGroup    string
	updatedEmail    string
}

type orgExpiryMutationRequest struct {
	name string
	path string
	body string
}

func newOrgExpiryMutationFixture(t *testing.T, h *p4Harness) orgExpiryMutationFixture {
	t.Helper()
	f := orgExpiryMutationFixture{
		updateTarget: h.createUser("s6-http-update-target", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE),
		statusTarget: h.createUser("s6-http-status-target", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE),
		deleteTarget: h.createUser("s6-http-delete-target", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE),
		pwdTarget:    h.createUser("s6-http-pwd-target", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE),
		assignPeer:   s5NewPeer(t, h, "s6-http-assign-peer", h.orgA.Id, 1),
		updateGroup:  h.addDeviceGroup(h.orgA.Id, "s6-http-update-dg"),
		deleteGroup:  h.addDeviceGroup(h.orgA.Id, "s6-http-delete-dg"),
		createdUser:  "s6-http-created",
		createdGroup: "s6-http-created-dg",
		updatedEmail: "s6-http-updated@example.com",
	}
	f.requests = []orgExpiryMutationRequest{
		{"users/create", "/api/admin/org/users/create", fmt.Sprintf(`{"username":%q}`, f.createdUser)},
		{"users/update", "/api/admin/org/users/update", fmt.Sprintf(`{"id":%d,"email":%q}`, f.updateTarget.Id, f.updatedEmail)},
		{"users/status", "/api/admin/org/users/status", fmt.Sprintf(`{"id":%d,"status":2}`, f.statusTarget.Id)},
		{"users/delete", "/api/admin/org/users/delete", fmt.Sprintf(`{"id":%d}`, f.deleteTarget.Id)},
		{"users/changePwd", "/api/admin/org/users/changePwd", fmt.Sprintf(`{"id":%d,"password":"s6-http-pass"}`, f.pwdTarget.Id)},
		{"device_group/create", "/api/admin/org/device_group/create", fmt.Sprintf(`{"name":%q}`, f.createdGroup)},
		{"peer/assign", "/api/admin/org/peer/assign", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, f.assignPeer.RowId, h.memberA.Id)},
	}
	f.featureRequests = []orgExpiryMutationRequest{
		{"device_group/update", "/api/admin/org/device_group/update",
			fmt.Sprintf(`{"id":%d,"name":"s6-http-updated-dg"}`, f.updateGroup.Id)},
		{"device_group/delete", "/api/admin/org/device_group/delete",
			fmt.Sprintf(`{"id":%d}`, f.deleteGroup.Id)},
	}
	return f
}

func TestOrgPortalExpiryReadAndLoginMatrix(t *testing.T) {
	for _, state := range []string{"valid", "grace", "expired", "profile_off"} {
		state := state
		t.Run(state, func(t *testing.T) {
			h := newP4Harness(t, true)
			s5EnsureAuditTables(t, h)
			orgExpiryInstallFakeLifecycle(t, h)
			orgExpiryApplyLicense(t, state)
			orgExpirySetPassword(t, h, h.orgAdminA, "expiry-password")

			if status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodGet, "/api/admin/user/current", "", nil); status != http.StatusOK || env.Code != 0 {
				t.Fatalf("current under %s status=%d code=%d raw=%s", state, status, env.Code, raw)
			}
			licenseEnv := h.mustOK(h.tokens["org-admin-a"], http.MethodGet, "/api/admin/org/license", "", nil)
			var projected service.OrgLicenseStatus
			if err := json.Unmarshal(licenseEnv.Data, &projected); err != nil {
				t.Fatalf("decode %s license projection: %v", state, err)
			}
			wantState := model.LicenseStateValid
			wantEnforced := true
			switch state {
			case "grace":
				wantState = model.LicenseStateGrace
			case "expired":
				wantState = model.LicenseStateExpired
			case "profile_off":
				wantState = model.LicenseStateExpired
				wantEnforced = false
			}
			if projected.State != wantState || projected.Enforced != wantEnforced {
				t.Fatalf("%s license projection state=%q enforced=%v, want state=%q enforced=%v",
					state, projected.State, projected.Enforced, wantState, wantEnforced)
			}

			loginStatus, loginEnv, loginRaw := h.request("", http.MethodPost, "/api/admin/login",
				fmt.Sprintf(`{"username":%q,"password":"expiry-password"}`, h.orgAdminA.Username), nil)
			if loginStatus != http.StatusOK || loginEnv.Code != 0 {
				t.Fatalf("login under %s status=%d code=%d raw=%s", state, loginStatus, loginEnv.Code, loginRaw)
			}
			var loginPayload struct {
				Token string `json:"token"`
			}
			if err := json.Unmarshal(loginEnv.Data, &loginPayload); err != nil || loginPayload.Token == "" {
				t.Fatalf("login payload under %s = %s err=%v", state, string(loginEnv.Data), err)
			}
			h.mustOK(loginPayload.Token, http.MethodGet, "/api/admin/org/current", "", nil)
			h.mustOK(h.tokens["org-admin-a"], http.MethodGet, "/api/admin/org/current", "", nil)

			for _, route := range orgExpiryReadRoutes(h) {
				status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodGet, route.path, "", nil)
				if state == "expired" && route.gated {
					if status != http.StatusOK || env.Code != 402 || env.Message != "feature not included in the current license" {
						t.Fatalf("%s gated read %s status=%d code=%d msg=%q raw=%s, want 402 feature not included",
							state, route.path, status, env.Code, env.Message, raw)
					}
					continue
				}
				if status != http.StatusOK || env.Code != 0 {
					t.Fatalf("%s read %s status=%d code=%d msg=%q raw=%s", state, route.path, status, env.Code, env.Message, raw)
				}
			}
		})
	}
}

func TestOrgPortalExpiryMutationMatrix(t *testing.T) {
	t.Run("expired rejects and allows Q10-A routes", func(t *testing.T) {
		h := newP4Harness(t, true)
		s5EnsureAuditTables(t, h)
		if err := h.db.AutoMigrate(&model.UserGroupRule{}); err != nil {
			t.Fatalf("migrate user group rules: %v", err)
		}
		fake := orgExpiryInstallFakeLifecycle(t, h)
		orgExpiryApplyLicense(t, "expired")
		f := newOrgExpiryMutationFixture(t, h)

		usersBefore := orgExpiryRowCount(t, h, &model.User{}, "")
		tokensBefore := orgExpiryRowCount(t, h, &model.UserToken{}, "")
		auditsBefore := orgExpiryTotalAudits(t, h)
		groupsBefore := orgExpiryRowCount(t, h, &model.DeviceGroup{}, "organization_id = ?", h.orgA.Id)
		peersBefore := orgExpiryRowCount(t, h, &model.Peer{}, "")
		for _, req := range f.requests {
			status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodPost, req.path, req.body, nil)
			if status != http.StatusOK || env.Code != 402 || env.Message != "license expired" {
				t.Fatalf("expired %s status=%d code=%d msg=%q raw=%s, want 402 license expired",
					req.name, status, env.Code, env.Message, raw)
			}
		}
		if got := orgExpiryRowCount(t, h, &model.User{}, ""); got != usersBefore {
			t.Fatalf("expired rejections changed users %d -> %d", usersBefore, got)
		}
		if got := orgExpiryRowCount(t, h, &model.UserToken{}, ""); got != tokensBefore {
			t.Fatalf("expired rejections changed tokens %d -> %d", tokensBefore, got)
		}
		if got := orgExpiryTotalAudits(t, h); got != auditsBefore {
			t.Fatalf("expired rejections wrote audits %d -> %d", auditsBefore, got)
		}
		if got := orgExpiryRowCount(t, h, &model.DeviceGroup{}, "organization_id = ?", h.orgA.Id); got != groupsBefore {
			t.Fatalf("expired rejections changed device groups %d -> %d", groupsBefore, got)
		}
		if got := orgExpiryRowCount(t, h, &model.Peer{}, ""); got != peersBefore {
			t.Fatalf("expired rejections changed peers %d -> %d", peersBefore, got)
		}
		for _, target := range []*model.User{f.updateTarget, f.statusTarget, f.deleteTarget, f.pwdTarget} {
			var stored model.User
			if err := h.db.First(&stored, target.Id).Error; err != nil {
				t.Fatalf("load target %d: %v", target.Id, err)
			}
			if stored.Email != "" || stored.Status != model.COMMON_STATUS_ENABLE ||
				stored.Password != "" || stored.OrgRole != model.OrgRoleMember {
				t.Fatalf("expired rejection changed target %d: %+v", target.Id, stored)
			}
		}
		var storedPeer model.Peer
		if err := h.db.First(&storedPeer, f.assignPeer.RowId).Error; err != nil {
			t.Fatalf("load assign peer: %v", err)
		}
		if storedPeer.UserId != 0 || storedPeer.GroupId != 0 ||
			storedPeer.AssignmentState != model.PeerAssignmentStateNone {
			t.Fatalf("expired assignment changed peer: %+v", storedPeer)
		}
		if got := orgExpiryRowCount(t, h, &model.User{}, "username = ?", f.createdUser); got != 0 {
			t.Fatalf("expired create wrote %d users", got)
		}
		if got := orgExpiryRowCount(t, h, &model.DeviceGroup{}, "name = ?", f.createdGroup); got != 0 {
			t.Fatalf("expired device group create wrote %d rows", got)
		}
		h.mustOK(h.tokens["org-admin-a"], http.MethodGet, "/api/admin/org/current", "", nil)

		statusPeer := s5NewPeer(t, h, "s6-http-status-peer", h.orgA.Id, 2)
		fake.getResults[*statusPeer.Guid] = &service.PeerRegistration{
			Guid: *statusPeer.Guid, Id: statusPeer.Id, Uuid: statusPeer.Uuid, Status: 1,
		}
		h.mustOK(h.tokens["org-admin-a"], http.MethodPost, "/api/admin/org/peer/status",
			fmt.Sprintf(`{"row_id":%d,"status":1}`, statusPeer.RowId), nil)
		storedStatus := loadRouterPeer(t, h, statusPeer.RowId)
		if storedStatus.HbbsStatus == nil || *storedStatus.HbbsStatus != 1 || storedStatus.HbbsStatusAt == 0 {
			t.Fatalf("expired peer status projection = %+v", storedStatus)
		}

		deletePeer := s5NewPeer(t, h, "s6-http-delete-peer", h.orgA.Id, 3)
		h.mustOK(h.tokens["org-admin-a"], http.MethodPost, "/api/admin/org/peer/delete",
			fmt.Sprintf(`{"row_id":%d}`, deletePeer.RowId), nil)
		if storedDelete := loadRouterPeer(t, h, deletePeer.RowId); storedDelete.MatchState != model.PeerMatchStateRegistrationGone {
			t.Fatalf("expired peer delete projection = %+v", storedDelete)
		}

		// Device-group update/delete have no expired-license gate, but an
		// expired license carries the Free tier feature set, so the preserved
		// feature guard answers feature_not_included rather than
		// license_expired. Profile off ignores the stored expired license and
		// runs the same requests successfully in the matrix below.
		for _, req := range f.featureRequests {
			status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodPost, req.path, req.body, nil)
			if status != http.StatusOK || env.Code != 402 || env.Message != "feature not included in the current license" {
				t.Fatalf("expired %s status=%d code=%d msg=%q raw=%s, want 402 feature not included",
					req.name, status, env.Code, env.Message, raw)
			}
		}
		var storedUpdateGroup model.DeviceGroup
		if err := h.db.First(&storedUpdateGroup, f.updateGroup.Id).Error; err != nil || storedUpdateGroup.Name != "s6-http-update-dg" {
			t.Fatalf("expired feature-gated device group update = %+v err=%v", storedUpdateGroup, err)
		}
		if got := orgExpiryRowCount(t, h, &model.DeviceGroup{}, "id = ?", f.deleteGroup.Id); got != 1 {
			t.Fatalf("expired feature-gated device group delete left %d rows, want 1", got)
		}

		createEnv := h.mustOK(h.tokens["global-admin"], http.MethodPost, "/api/admin/organization/create",
			`{"name":"S6 HTTP Remediation","seat_limit":1}`, nil)
		var createdOrg struct {
			Id        uint `json:"id"`
			Status    int  `json:"status"`
			SeatLimit int  `json:"seat_limit"`
		}
		if err := json.Unmarshal(createEnv.Data, &createdOrg); err != nil || createdOrg.Id == 0 {
			t.Fatalf("expired org create = %+v err=%v", createdOrg, err)
		}
		h.mustOK(h.tokens["global-admin"], http.MethodPost, "/api/admin/organization/update",
			fmt.Sprintf(`{"id":%d,"name":"S6 HTTP Remediation Renamed","seat_limit":2}`, createdOrg.Id), nil)
		h.mustOK(h.tokens["global-admin"], http.MethodPost, "/api/admin/organization/disable",
			fmt.Sprintf(`{"id":%d}`, createdOrg.Id), nil)
		h.mustOK(h.tokens["global-admin"], http.MethodPost, "/api/admin/organization/update",
			fmt.Sprintf(`{"id":%d,"status":1}`, createdOrg.Id), nil)
		h.mustOK(h.tokens["global-admin"], http.MethodPost, "/api/admin/organization/disable",
			fmt.Sprintf(`{"id":%d}`, createdOrg.Id), nil)
		h.mustOK(h.tokens["global-admin"], http.MethodPost, "/api/admin/organization/delete",
			fmt.Sprintf(`{"id":%d}`, createdOrg.Id), nil)
		if got := orgExpiryRowCount(t, h, &model.Organization{}, "id = ?", createdOrg.Id); got != 0 {
			t.Fatalf("expired org delete left %d org rows", got)
		}
		if got := orgExpiryRowCount(t, h, &model.Group{}, "organization_id = ?", createdOrg.Id); got != 0 {
			t.Fatalf("expired org delete left %d group rows", got)
		}
		if got := orgExpiryAuditCount(t, h, "action = ? AND object_id = ?",
			model.ServerAuditActionOrganizationDelete, fmt.Sprint(createdOrg.Id)); got != 1 {
			t.Fatalf("expired org delete audits = %d, want 1", got)
		}
	})

	for _, state := range []string{"valid", "grace", "profile_off"} {
		state := state
		t.Run("allows mutations "+state, func(t *testing.T) {
			h := newP4Harness(t, true)
			s5EnsureAuditTables(t, h)
			orgExpiryInstallFakeLifecycle(t, h)
			orgExpiryApplyLicense(t, state)
			f := newOrgExpiryMutationFixture(t, h)
			for _, req := range append(append([]orgExpiryMutationRequest{}, f.requests...), f.featureRequests...) {
				status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodPost, req.path, req.body, nil)
				if status != http.StatusOK || env.Code != 0 {
					t.Fatalf("%s %s status=%d code=%d msg=%q raw=%s", state, req.name, status, env.Code, env.Message, raw)
				}
			}
			if got := orgExpiryRowCount(t, h, &model.User{}, "username = ?", f.createdUser); got != 1 {
				t.Fatalf("%s created users = %d, want 1", state, got)
			}
			if stored := loadRouterUser(t, h, f.updateTarget.Id); stored.Email != f.updatedEmail {
				t.Fatalf("%s update target = %+v", state, stored)
			}
			if stored := loadRouterUser(t, h, f.statusTarget.Id); stored.Status != model.COMMON_STATUS_DISABLED {
				t.Fatalf("%s status target = %+v", state, stored)
			}
			if stored := loadRouterUser(t, h, f.deleteTarget.Id); stored.Status != model.COMMON_STATUS_DISABLED {
				t.Fatalf("%s delete target = %+v", state, stored)
			}
			if stored := loadRouterUser(t, h, f.pwdTarget.Id); stored.Password == "" {
				t.Fatalf("%s password target not updated", state)
			}
			if got := orgExpiryRowCount(t, h, &model.DeviceGroup{}, "name = ?", f.createdGroup); got != 1 {
				t.Fatalf("%s created device groups = %d, want 1", state, got)
			}
			if stored := loadRouterPeer(t, h, f.assignPeer.RowId); stored.UserId != h.memberA.Id {
				t.Fatalf("%s assigned peer = %+v", state, stored)
			}
			var storedGroup model.DeviceGroup
			if err := h.db.First(&storedGroup, f.updateGroup.Id).Error; err != nil || storedGroup.Name != "s6-http-updated-dg" {
				t.Fatalf("%s updated device group = %+v err=%v", state, storedGroup, err)
			}
			if got := orgExpiryRowCount(t, h, &model.DeviceGroup{}, "id = ?", f.deleteGroup.Id); got != 0 {
				t.Fatalf("%s deleted device group rows = %d, want 0", state, got)
			}
		})
	}

	t.Run("valid feature gap reports feature_not_included not license_expired", func(t *testing.T) {
		h := newP4Harness(t, true)
		s5EnsureAuditTables(t, h)
		orgExpiryInstallFakeLifecycle(t, h)
		now := time.Now().UTC()
		applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
			Version:       service.LicenseArtifactVersion,
			LicenseId:     "s6-http-missing-feature",
			Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "s6-http-missing-feature"},
			Features:      []string{},
			Quotas:        map[string]uint64{},
			IssuedAt:      now.Add(-time.Hour).Unix(),
			NotBefore:     now.Add(-time.Hour).Unix(),
			ExpiresAt:     now.Add(24 * time.Hour).Unix(),
			PolicyVersion: "2026.1",
		})
		if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ name, method, path, body string }{
			{"user create", http.MethodPost, "/api/admin/org/users/create", `{"username":"s6-missing-feature"}`},
			{"group list", http.MethodGet, "/api/admin/org/group/list", ""},
		} {
			status, env, raw := h.request(h.tokens["org-admin-a"], tc.method, tc.path, tc.body, nil)
			if status != http.StatusOK || env.Code != 402 || env.Message != "feature not included in the current license" {
				t.Fatalf("%s status=%d code=%d msg=%q raw=%s, want 402 feature not included",
					tc.name, status, env.Code, env.Message, raw)
			}
		}
		h.mustOK(h.tokens["org-admin-a"], http.MethodGet, "/api/admin/org/users", "", nil)
	})
}

func TestOrgPortalExpiryDisabledOrgAndFlagOff(t *testing.T) {
	t.Run("disabled org 403 precedence under expired", func(t *testing.T) {
		h := newP4Harness(t, true)
		s5EnsureAuditTables(t, h)
		orgExpiryApplyLicense(t, "expired")
		disabledUser := h.createUser("s6-http-disabled-member", model.RoleSelfService,
			h.orgDisabled.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		h.grantToken(disabledUser, "s6-http-disabled-token")
		usersBefore := orgExpiryRowCount(t, h, &model.User{}, "")
		auditsBefore := orgExpiryTotalAudits(t, h)

		for _, tc := range []struct {
			name   string
			token  string
			method string
			path   string
			body   string
		}{
			{"disabled org current", "s6-http-disabled-token", http.MethodGet, "/api/admin/org/current", ""},
			{"disabled org create", "s6-http-disabled-token", http.MethodPost, "/api/admin/org/users/create", `{"username":"s6-http-disabled-created"}`},
			{"global admin disabled selection", h.tokens["global-admin"], http.MethodGet,
				fmt.Sprintf("/api/admin/org/current?org_id=%d", h.orgDisabled.Id), ""},
		} {
			status, env, raw := h.request(tc.token, tc.method, tc.path, tc.body, nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("%s status=%d code=%d msg=%q raw=%s, want 403 NoAccess", tc.name, status, env.Code, env.Message, raw)
			}
		}
		if got := orgExpiryRowCount(t, h, &model.User{}, ""); got != usersBefore {
			t.Fatalf("disabled org requests changed users %d -> %d", usersBefore, got)
		}
		if got := orgExpiryTotalAudits(t, h); got != auditsBefore {
			t.Fatalf("disabled org requests changed audits %d -> %d", auditsBefore, got)
		}
	})

	t.Run("flag off routes stay absent under expired license", func(t *testing.T) {
		h := newP4Harness(t, false)
		orgExpiryApplyLicense(t, "expired")
		if ent := service.AllService.LicenseService.Entitlements(); !ent.Enforced || ent.State != model.LicenseStateExpired {
			t.Fatalf("flag off expired entitlements = %+v", ent)
		}
		auditsBefore := orgExpiryTotalAudits(t, h)
		for _, tc := range []struct {
			name   string
			token  string
			method string
			path   string
			body   string
		}{
			{"org current", h.tokens["org-admin-a"], http.MethodGet, "/api/admin/org/current", ""},
			{"org users create", h.tokens["org-admin-a"], http.MethodPost, "/api/admin/org/users/create", `{"username":"s6-flag-off"}`},
			{"organization create", h.tokens["global-admin"], http.MethodPost, "/api/admin/organization/create", `{"name":"S6 Flag Off"}`},
		} {
			status, _, raw := h.request(tc.token, tc.method, tc.path, tc.body, nil)
			if status != http.StatusNotFound {
				t.Fatalf("flag off %s status=%d raw=%s, want 404", tc.name, status, raw)
			}
		}
		h.mustOK(h.tokens["global-admin"], http.MethodGet, "/api/admin/user/current", "", nil)
		if got := orgExpiryTotalAudits(t, h); got != auditsBefore {
			t.Fatalf("flag off requests changed audits %d -> %d", auditsBefore, got)
		}
	})
}

func loadRouterUser(t *testing.T, h *p4Harness, id uint) model.User {
	t.Helper()
	var user model.User
	if err := h.db.First(&user, id).Error; err != nil {
		t.Fatalf("load router user %d: %v", id, err)
	}
	return user
}
