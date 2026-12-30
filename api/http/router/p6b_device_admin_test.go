package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func p6bRouterToken(t *testing.T, h *p4Harness, orgID uint, name string) *model.DeviceApiToken {
	t.Helper()
	token := &model.DeviceApiToken{
		OrganizationId: orgID, Name: name,
		TokenHash: service.HashDeviceTokenSecret("dfd_" + name + fmt.Sprint(orgID)),
		Scopes:    model.DeviceTokenScopeDevicesWrite,
		ExpiresAt: 4102444800,
	}
	if err := h.db.Create(token).Error; err != nil {
		t.Fatalf("seed device token %s: %v", name, err)
	}
	return token
}

func p6bDeviceGroupNames(t *testing.T, env orgEnvelope) map[string]bool {
	t.Helper()
	var page struct {
		List []struct {
			Name string `json:"name"`
		} `json:"list"`
	}
	if err := json.Unmarshal(env.Data, &page); err != nil {
		t.Fatalf("decode device group list %s: %v", string(env.Data), err)
	}
	names := make(map[string]bool, len(page.List))
	for _, row := range page.List {
		names[row.Name] = true
	}
	return names
}

func p6bDeviceTokenIDs(t *testing.T, env orgEnvelope) map[uint]bool {
	t.Helper()
	var page struct {
		List []struct {
			Id uint `json:"id"`
		} `json:"list"`
	}
	if err := json.Unmarshal(env.Data, &page); err != nil {
		t.Fatalf("decode device token list %s: %v", string(env.Data), err)
	}
	ids := make(map[uint]bool, len(page.List))
	for _, row := range page.List {
		ids[row.Id] = true
	}
	return ids
}

func TestP6bDeviceAdminScopeAndOrgQuery(t *testing.T) {
	h := newP4Harness(t, true)
	zeroGroup := h.addDeviceGroup(0, "P6b Device Group Zero")

	// Device group directory: org_admin sees only its own organization and
	// ignores injected org_id; global staff keep the legacy global list;
	// org_member is denied by the dual-role guard.
	status, env, raw := h.adminCall("org-admin-a", http.MethodGet,
		"/api/admin/device_group/list?page=1&page_size=100&org_id="+fmt.Sprint(h.orgB.Id), "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org admin group list = %d code=%d raw=%s", status, env.Code, raw)
	}
	names := p6bDeviceGroupNames(t, env)
	if !names[h.deviceGroupA.Name] || names[h.deviceGroupB.Name] || names[zeroGroup.Name] {
		t.Fatalf("org admin group list = %v", names)
	}
	env = p6PeerMustOK(t, h, "global-admin", http.MethodGet, "/api/admin/device_group/list?page=1&page_size=100", "")
	names = p6bDeviceGroupNames(t, env)
	if !names[h.deviceGroupA.Name] || !names[h.deviceGroupB.Name] || !names[zeroGroup.Name] {
		t.Fatalf("global admin group list = %v", names)
	}
	_, env, _ = h.adminCall("member-a", http.MethodGet, "/api/admin/device_group/list", "")
	if env.Code != 403 {
		t.Fatalf("org_member group list code = %d, want 403", env.Code)
	}

	// Create: org_admin owns the injected-free organization and ignores
	// invalid or foreign org_id query values; global staff must select a
	// validated enabled org_id.
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost,
		"/api/admin/device_group/create?org_id=not-a-number", `{"name":"P6b A Created"}`)
	var createdA model.DeviceGroup
	if err := h.db.Where("name = ?", "P6b A Created").First(&createdA).Error; err != nil || createdA.OrganizationId != h.orgA.Id {
		t.Fatalf("org admin created group = %+v err=%v", createdA, err)
	}
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost,
		"/api/admin/device_group/create?org_id="+fmt.Sprint(h.orgB.Id), `{"name":"P6b A Created Ignore"}`)
	var ignored model.DeviceGroup
	if err := h.db.Where("name = ?", "P6b A Created Ignore").First(&ignored).Error; err != nil || ignored.OrganizationId != h.orgA.Id {
		t.Fatalf("org admin ignored org_id = %+v err=%v", ignored, err)
	}
	_ = env
	for _, tc := range []struct {
		name string
		path string
	}{
		{"missing", "/api/admin/device_group/create"},
		{"malformed", "/api/admin/device_group/create?org_id=abc"},
		{"nonexistent", "/api/admin/device_group/create?org_id=999999"},
		{"disabled", "/api/admin/device_group/create?org_id=" + fmt.Sprint(h.orgDisabled.Id)},
	} {
		_, env, raw := h.adminCall("global-admin", http.MethodPost, tc.path, `{"name":"P6b Bad `+tc.name+`"}`)
		if env.Code != 101 || env.Message != "Params error" {
			t.Fatalf("global create %s = code=%d msg=%q raw=%s", tc.name, env.Code, env.Message, raw)
		}
	}
	var createdB model.DeviceGroup
	env = p6PeerMustOK(t, h, "global-admin", http.MethodPost,
		"/api/admin/device_group/create?org_id="+fmt.Sprint(h.orgB.Id), `{"name":"P6b B Created"}`)
	if err := h.db.Where("name = ?", "P6b B Created").First(&createdB).Error; err != nil || createdB.OrganizationId != h.orgB.Id {
		t.Fatalf("global created group = %+v err=%v", createdB, err)
	}

	// Detail/update/delete: foreign and absent rows return the same not-found
	// envelope with no side effect; update changes only the name.
	_, env, _ = h.adminCall("org-admin-a", http.MethodGet, "/api/admin/device_group/detail/"+fmt.Sprint(createdA.Id), "")
	if env.Code != 0 {
		t.Fatalf("own group detail code = %d", env.Code)
	}
	_, envForeign, rawForeign := h.adminCall("org-admin-a", http.MethodGet,
		"/api/admin/device_group/detail/"+fmt.Sprint(h.deviceGroupB.Id), "")
	_, envMissing, rawMissing := h.adminCall("org-admin-a", http.MethodGet,
		"/api/admin/device_group/detail/999999", "")
	if envForeign.Code != 101 || envForeign.Message != "Item not found" || rawForeign != rawMissing {
		t.Fatalf("foreign/missing detail = %+v vs %+v", envForeign, envMissing)
	}
	_ = env
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost, "/api/admin/device_group/update",
		fmt.Sprintf(`{"id":%d,"name":"P6b A Renamed","organization_id":%d,"org_id":%d}`, createdA.Id, h.orgB.Id, h.orgB.Id))
	var updated model.DeviceGroup
	if err := h.db.First(&updated, createdA.Id).Error; err != nil || updated.Name != "P6b A Renamed" ||
		updated.OrganizationId != h.orgA.Id {
		t.Fatalf("updated group = %+v err=%v", updated, err)
	}
	for _, id := range []uint{h.deviceGroupB.Id, 999999} {
		_, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/device_group/update",
			fmt.Sprintf(`{"id":%d,"name":"forbidden"}`, id))
		if env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("foreign/missing update %d = code=%d msg=%q raw=%s", id, env.Code, env.Message, raw)
		}
	}
	if saved := h.db.First(&model.DeviceGroup{}, h.deviceGroupB.Id); saved.Error != nil {
		t.Fatal(saved.Error)
	}
	_, env, _ = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/device_group/delete",
		fmt.Sprintf(`{"id":%d}`, h.deviceGroupB.Id))
	if env.Code != 101 || env.Message != "Item not found" {
		t.Fatalf("foreign delete code=%d msg=%q", env.Code, env.Message)
	}
	if err := h.db.First(&model.DeviceGroup{}, h.deviceGroupB.Id).Error; err != nil {
		t.Fatalf("foreign delete removed group: %v", err)
	}

	// Device tokens: scope filtering, create org selection, revoke isolation,
	// unconsumed deployment cleanup and idempotent audit.
	tokenA := p6bRouterToken(t, h, h.orgA.Id, "p6b-token-a")
	tokenB := p6bRouterToken(t, h, h.orgB.Id, "p6b-token-b")
	tokenZero := p6bRouterToken(t, h, 0, "p6b-token-zero")
	status, env, raw = h.adminCall("org-admin-a", http.MethodGet,
		"/api/admin/device_token/list?page=1&page_size=100&org_id="+fmt.Sprint(h.orgB.Id), "")
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org admin token list = %d code=%d raw=%s", status, env.Code, raw)
	}
	ids := p6bDeviceTokenIDs(t, env)
	if !ids[tokenA.Id] || ids[tokenB.Id] || ids[tokenZero.Id] {
		t.Fatalf("org admin token list = %v", ids)
	}
	env = p6PeerMustOK(t, h, "global-admin", http.MethodGet, "/api/admin/device_token/list?page=1&page_size=100", "")
	ids = p6bDeviceTokenIDs(t, env)
	if !ids[tokenA.Id] || !ids[tokenB.Id] || !ids[tokenZero.Id] {
		t.Fatalf("global admin token list = %v", ids)
	}
	_, env, _ = h.adminCall("member-a", http.MethodGet, "/api/admin/device_token/list", "")
	if env.Code != 403 {
		t.Fatalf("org_member token list code = %d", env.Code)
	}

	_, createdEnv, createdRaw := h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/device_token/create?org_id=not-a-number",
		`{"name":"p6b-token-created-a","scopes":["devices:read"]}`)
	if createdEnv.Code != 0 {
		t.Fatalf("org admin token create = %+v raw=%s", createdEnv, createdRaw)
	}
	if strings.Contains(createdRaw, "organization_id") {
		t.Fatalf("token create response exposed organization_id: %s", createdRaw)
	}
	var createdToken model.DeviceApiToken
	if err := h.db.Where("name = ?", "p6b-token-created-a").First(&createdToken).Error; err != nil ||
		createdToken.OrganizationId != h.orgA.Id {
		t.Fatalf("created token = %+v err=%v", createdToken, err)
	}
	createAudits := h.auditRows(h.orgA.Id, model.ServerAuditActionDeviceTokenCreate)
	if len(createAudits) != 1 || createAudits[0].OrganizationId != h.orgA.Id {
		t.Fatalf("created token audits = %+v", createAudits)
	}
	env = p6PeerMustOK(t, h, "org-admin-a", http.MethodPost,
		"/api/admin/device_token/create?org_id="+fmt.Sprint(h.orgB.Id),
		`{"name":"p6b-token-created-a2","scopes":["devices:read"]}`)
	var createdToken2 model.DeviceApiToken
	if err := h.db.Where("name = ?", "p6b-token-created-a2").First(&createdToken2).Error; err != nil ||
		createdToken2.OrganizationId != h.orgA.Id {
		t.Fatalf("org admin ignored org_id token = %+v err=%v", createdToken2, err)
	}
	tokenCountBefore := p6bCountRows(t, h, &model.DeviceApiToken{})
	auditCountBefore := p6bCountRows(t, h, &model.ServerAudit{})
	for _, tc := range []struct {
		name string
		path string
	}{
		{"missing", "/api/admin/device_token/create"},
		{"malformed", "/api/admin/device_token/create?org_id=abc"},
		{"nonexistent", "/api/admin/device_token/create?org_id=999999"},
		{"disabled", "/api/admin/device_token/create?org_id=" + fmt.Sprint(h.orgDisabled.Id)},
	} {
		_, env, raw := h.adminCall("global-admin", http.MethodPost, tc.path,
			`{"name":"p6b-bad-`+tc.name+`","scopes":["devices:read"]}`)
		if env.Code != 101 || env.Message != "Params error" {
			t.Fatalf("global token create %s = code=%d msg=%q raw=%s", tc.name, env.Code, env.Message, raw)
		}
	}
	if p6bCountRows(t, h, &model.DeviceApiToken{}) != tokenCountBefore ||
		p6bCountRows(t, h, &model.ServerAudit{}) != auditCountBefore {
		t.Fatal("rejected global token create wrote a token or audit")
	}
	env = p6PeerMustOK(t, h, "global-admin", http.MethodPost,
		"/api/admin/device_token/create?org_id="+fmt.Sprint(h.orgB.Id),
		`{"name":"p6b-token-created-b","scopes":["devices:read"]}`)
	var createdTokenB model.DeviceApiToken
	if err := h.db.Where("name = ?", "p6b-token-created-b").First(&createdTokenB).Error; err != nil ||
		createdTokenB.OrganizationId != h.orgB.Id {
		t.Fatalf("global created token = %+v err=%v", createdTokenB, err)
	}
	if rows := h.auditRows(h.orgB.Id, model.ServerAuditActionDeviceTokenCreate); len(rows) != 1 {
		t.Fatalf("global created token audits = %+v", rows)
	}
	_ = env

	// Revoke isolation and idempotence.
	unconsumed := &model.DeviceDeployment{Id: "p6b-revoke-unconsumed", OrganizationId: h.orgA.Id, TokenId: tokenA.Id, ExpiresAt: 4102444800}
	consumed := &model.DeviceDeployment{Id: "p6b-revoke-consumed", OrganizationId: h.orgA.Id, TokenId: tokenA.Id, ExpiresAt: 4102444800, ConsumedAt: 123}
	for _, row := range []*model.DeviceDeployment{unconsumed, consumed} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	_, envForeign, rawForeign = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/device_token/revoke",
		fmt.Sprintf(`{"id":%d}`, tokenB.Id))
	_, envMissing, rawMissing = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/device_token/revoke",
		`{"id":999999}`)
	if envForeign.Code != 101 || envForeign.Message != "Item not found" || rawForeign != rawMissing {
		t.Fatalf("foreign/missing revoke = %+v vs %+v", envForeign, envMissing)
	}
	if stored := loadRouterToken(t, h, tokenB.Id); stored.RevokedAt != 0 {
		t.Fatalf("foreign revoke changed token: %+v", stored)
	}
	_, env, _ = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/device_token/revoke",
		fmt.Sprintf(`{"id":%d}`, tokenA.Id))
	if env.Code != 0 {
		t.Fatalf("own revoke code = %d", env.Code)
	}
	if stored := loadRouterToken(t, h, tokenA.Id); stored.RevokedAt == 0 {
		t.Fatal("own revoke did not revoke")
	}
	if err := h.db.First(&model.DeviceDeployment{}, unconsumed.RowId).Error; err == nil {
		t.Fatal("revoke kept unconsumed deployment")
	}
	if err := h.db.First(&model.DeviceDeployment{}, consumed.RowId).Error; err != nil {
		t.Fatalf("revoke removed consumed deployment: %v", err)
	}
	if rows := h.auditRows(h.orgA.Id, model.ServerAuditActionDeviceTokenRevoke); len(rows) != 1 {
		t.Fatalf("revoke audits = %+v", rows)
	}
	leftover := &model.DeviceDeployment{Id: "p6b-revoke-leftover", OrganizationId: h.orgA.Id, TokenId: tokenA.Id, ExpiresAt: 4102444800}
	if err := h.db.Create(leftover).Error; err != nil {
		t.Fatal(err)
	}
	_, env, _ = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/device_token/revoke",
		fmt.Sprintf(`{"id":%d}`, tokenA.Id))
	if env.Code != 0 {
		t.Fatalf("repeat revoke code = %d", env.Code)
	}
	if err := h.db.First(&model.DeviceDeployment{}, leftover.RowId).Error; err == nil {
		t.Fatal("repeat revoke kept leftover deployment")
	}
	if rows := h.auditRows(h.orgA.Id, model.ServerAuditActionDeviceTokenRevoke); len(rows) != 1 {
		t.Fatalf("repeat revoke wrote second audit: %+v", rows)
	}
	_, env, _ = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/device_token/revoke",
		fmt.Sprintf(`{"id":%d}`, tokenZero.Id))
	if env.Code != 101 || env.Message != "Item not found" {
		t.Fatalf("org zero token revoke = %+v", env)
	}
	if stored := loadRouterToken(t, h, tokenZero.Id); stored.RevokedAt != 0 {
		t.Fatalf("org zero token changed: %+v", stored)
	}
	_, env, _ = h.adminCall("global-admin", http.MethodPost, "/api/admin/device_token/revoke",
		fmt.Sprintf(`{"id":%d}`, tokenB.Id))
	if env.Code != 0 {
		t.Fatalf("global revoke code = %d", env.Code)
	}
	if rows := h.auditRows(h.orgB.Id, model.ServerAuditActionDeviceTokenRevoke); len(rows) != 1 {
		t.Fatalf("global revoke audits = %+v", rows)
	}
}

func loadRouterToken(t *testing.T, h *p4Harness, id uint) model.DeviceApiToken {
	t.Helper()
	var token model.DeviceApiToken
	if err := h.db.First(&token, id).Error; err != nil {
		t.Fatalf("load token %d: %v", id, err)
	}
	return token
}

func p6bCountRows(t *testing.T, h *p4Harness, value any) int64 {
	t.Helper()
	var count int64
	if err := h.db.Model(value).Count(&count).Error; err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return count
}

func p6bCountWhere(t *testing.T, h *p4Harness, value any, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := h.db.Model(value).Where(query, args...).Count(&count).Error; err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return count
}

func TestP6bDeviceCreateExpiredLicense(t *testing.T) {
	h := newP4Harness(t, true)
	now := time.Now().UTC()
	applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
		Version:       service.LicenseArtifactVersion,
		LicenseId:     "p6b-expired-license",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "p6b-expired"},
		Features:      model.LicenseFeatureIDs(),
		IssuedAt:      now.Add(-60 * 24 * time.Hour).Unix(),
		NotBefore:     now.Add(-60 * 24 * time.Hour).Unix(),
		ExpiresAt:     now.Add(-30 * 24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	})
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	tokenCount := p6bCountRows(t, h, &model.DeviceApiToken{})
	groupCount := p6bCountRows(t, h, &model.DeviceGroup{})
	auditCount := p6bCountRows(t, h, &model.ServerAudit{})
	_, env, raw := h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/device_group/create", `{"name":"p6b-expired-group"}`)
	if env.Code != 402 || env.Message != "license expired" {
		t.Fatalf("expired group create = code=%d msg=%q raw=%s", env.Code, env.Message, raw)
	}
	_, env, raw = h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/device_token/create", `{"name":"p6b-expired-token","scopes":["devices:read"]}`)
	if env.Code != 402 || env.Message != "license expired" {
		t.Fatalf("expired token create = code=%d msg=%q raw=%s", env.Code, env.Message, raw)
	}
	if p6bCountRows(t, h, &model.DeviceApiToken{}) != tokenCount ||
		p6bCountRows(t, h, &model.DeviceGroup{}) != groupCount ||
		p6bCountRows(t, h, &model.ServerAudit{}) != auditCount {
		t.Fatal("expired license create wrote a row or audit")
	}
}

func TestP6bDeviceGroupDeleteOrgScoping(t *testing.T) {
	h := newP4Harness(t, true)
	groupA := h.addDeviceGroup(h.orgA.Id, "P6b Delete Group A")
	ownedA := &model.Peer{Id: "p6b-del-owned-a", Uuid: "p6b-del-a", OrganizationId: h.orgA.Id, GroupId: groupA.Id, MatchState: model.PeerMatchStateMatched}
	foreignA := &model.Peer{Id: "p6b-del-foreign-a", Uuid: "p6b-del-fa", OrganizationId: h.orgB.Id, GroupId: groupA.Id, MatchState: model.PeerMatchStateMatched}
	for _, row := range []*model.Peer{ownedA, foreignA} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	grant := &model.DeviceGroupGrant{DeviceGroupId: groupA.Id, GranteeType: model.GranteeTypeUser, GranteeId: h.memberA.Id}
	if err := h.db.Create(grant).Error; err != nil {
		t.Fatal(err)
	}
	_, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/device_group/delete",
		fmt.Sprintf(`{"id":%d}`, groupA.Id))
	if env.Code != 0 {
		t.Fatalf("tenant group delete = code=%d raw=%s", env.Code, raw)
	}
	if err := h.db.First(&model.DeviceGroup{}, groupA.Id).Error; err == nil {
		t.Fatal("tenant delete kept group")
	}
	var storedOwned, storedForeign model.Peer
	if err := h.db.First(&storedOwned, "id = ?", ownedA.Id).Error; err != nil || storedOwned.GroupId != 0 ||
		storedOwned.OrganizationId != h.orgA.Id {
		t.Fatalf("tenant delete owned peer = %+v err=%v", storedOwned, err)
	}
	if err := h.db.First(&storedForeign, "id = ?", foreignA.Id).Error; err != nil || storedForeign.GroupId != groupA.Id ||
		storedForeign.OrganizationId != h.orgB.Id {
		t.Fatalf("tenant delete mutated foreign peer = %+v err=%v", storedForeign, err)
	}
	if p6bCountWhere(t, h, &model.DeviceGroupGrant{}, "device_group_id = ?", groupA.Id) != 0 {
		t.Fatal("tenant delete kept grants")
	}
	rows := h.auditRows(h.orgA.Id, model.ServerAuditActionDeviceGroupDelete)
	if len(rows) != 1 || rows[0].OrganizationId != h.orgA.Id || rows[0].Result != model.ServerAuditResultSuccess ||
		rows[0].Context != "cleared_peers=1 removed_grants=1" {
		t.Fatalf("tenant delete audit = %+v", rows)
	}

	// Global staff delete keeps the legacy clearing of every peer row carrying
	// the deleted group id while preserving each peer's organization.
	groupB := h.addDeviceGroup(h.orgB.Id, "P6b Delete Group B")
	ownedB := &model.Peer{Id: "p6b-del-owned-b", Uuid: "p6b-del-b", OrganizationId: h.orgB.Id, GroupId: groupB.Id, MatchState: model.PeerMatchStateMatched}
	foreignB := &model.Peer{Id: "p6b-del-foreign-b", Uuid: "p6b-del-fb", OrganizationId: h.orgA.Id, GroupId: groupB.Id, MatchState: model.PeerMatchStateMatched}
	for _, row := range []*model.Peer{ownedB, foreignB} {
		if err := h.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	_, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/device_group/delete",
		fmt.Sprintf(`{"id":%d}`, groupB.Id))
	if env.Code != 0 {
		t.Fatalf("global group delete = code=%d raw=%s", env.Code, raw)
	}
	for _, tc := range []struct {
		id  string
		org uint
	}{{ownedB.Id, h.orgB.Id}, {foreignB.Id, h.orgA.Id}} {
		var peer model.Peer
		if err := h.db.First(&peer, "id = ?", tc.id).Error; err != nil || peer.GroupId != 0 || peer.OrganizationId != tc.org {
			t.Fatalf("global delete peer %s = %+v err=%v", tc.id, peer, err)
		}
	}
	rows = h.auditRows(h.orgB.Id, model.ServerAuditActionDeviceGroupDelete)
	if len(rows) != 1 || rows[0].Context != "cleared_peers=2 removed_grants=0" {
		t.Fatalf("global delete audit = %+v", rows)
	}
}

func TestAdminGroupOrgContract(t *testing.T) {
	t.Run("flag on", func(t *testing.T) {
		h := newP4Harness(t, true)
		if err := h.db.AutoMigrate(&model.UserGroupRule{}); err != nil {
			t.Fatal(err)
		}
		for _, op := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/admin/group/list", ""},
			{http.MethodGet, "/api/admin/group/detail/1", ""},
			{http.MethodPost, "/api/admin/group/create", `{"name":"org-admin-group"}`},
			{http.MethodPost, "/api/admin/group/update", `{"id":1,"name":"org-admin-edit"}`},
			{http.MethodPost, "/api/admin/group/delete", `{"id":1}`},
		} {
			_, env, raw := h.adminCall("org-admin-a", op.method, op.path, op.body)
			if env.Code != 403 {
				t.Fatalf("org_admin %s %s code=%d raw=%s, want 403", op.method, op.path, env.Code, raw)
			}
		}
		for _, tc := range []struct{ name, path string }{
			{"missing", "/api/admin/group/create"},
			{"malformed", "/api/admin/group/create?org_id=abc"},
			{"unknown", "/api/admin/group/create?org_id=999999"},
			{"disabled", "/api/admin/group/create?org_id=" + fmt.Sprint(h.orgDisabled.Id)},
		} {
			_, env, raw := h.adminCall("global-admin", http.MethodPost, tc.path, `{"name":"bad-`+tc.name+`"}`)
			if env.Code != 101 || env.Message != "Params error" {
				t.Fatalf("global create %s = code=%d msg=%q raw=%s", tc.name, env.Code, env.Message, raw)
			}
		}
		if zeroGroups := p6bCountWhere(t, h, &model.Group{}, "organization_id = 0"); zeroGroups != 0 {
			t.Fatalf("failed flag-on create stored org-0 groups = %d", zeroGroups)
		}
		p6PeerMustOK(t, h, "global-admin", http.MethodPost,
			"/api/admin/group/create?org_id="+fmt.Sprint(h.orgA.Id), `{"name":"Global Group A","type":2}`)
		var createdA model.Group
		if err := h.db.Where("name = ?", "Global Group A").First(&createdA).Error; err != nil ||
			createdA.OrganizationId != h.orgA.Id || createdA.Type != model.GroupTypeShare {
			t.Fatalf("global created group A = %+v err=%v", createdA, err)
		}
		p6PeerMustOK(t, h, "global-admin", http.MethodPost,
			"/api/admin/group/create?org_id="+fmt.Sprint(h.orgB.Id), `{"name":"Global Group B","type":1}`)
		var createdB model.Group
		if err := h.db.Where("name = ?", "Global Group B").First(&createdB).Error; err != nil || createdB.OrganizationId != h.orgB.Id {
			t.Fatalf("global created group B = %+v err=%v", createdB, err)
		}
		p6PeerMustOK(t, h, "global-admin", http.MethodPost, "/api/admin/group/update",
			fmt.Sprintf(`{"id":%d,"name":"Global Group B Renamed","type":2,"organization_id":%d}`, createdB.Id, h.orgA.Id))
		var updatedB model.Group
		if err := h.db.First(&updatedB, createdB.Id).Error; err != nil ||
			updatedB.Name != "Global Group B Renamed" || updatedB.Type != model.GroupTypeShare ||
			updatedB.OrganizationId != h.orgB.Id {
			t.Fatalf("global updated group B = %+v err=%v", updatedB, err)
		}
		if err := service.AllService.GroupService.UpdateInScope(service.GlobalScope(), &model.Group{
			IdModel: createdB.IdModel, Name: "Global Group B Service", Type: model.GroupTypeDefault,
			OrganizationId: h.orgA.Id,
		}); err != nil {
			t.Fatalf("service update group B: %v", err)
		}
		updatedB = model.Group{}
		if err := h.db.First(&updatedB, createdB.Id).Error; err != nil ||
			updatedB.Name != "Global Group B Service" || updatedB.Type != model.GroupTypeDefault ||
			updatedB.OrganizationId != h.orgB.Id {
			t.Fatalf("service updated group B = %+v err=%v", updatedB, err)
		}
		_, env, raw := h.adminCall("global-admin", http.MethodPost, "/api/admin/group/update",
			`{"id":999999,"name":"missing"}`)
		if env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("missing update code=%d msg=%q raw=%s", env.Code, env.Message, raw)
		}
		for _, tc := range []struct{ path, body string }{
			{"/api/admin/group/update", `{"id":0,"name":"invalid"}`},
			{"/api/admin/group/delete", `{"id":0}`},
		} {
			status, env, raw := h.adminCall("global-admin", http.MethodPost, tc.path, tc.body)
			if status != http.StatusOK || env.Code != 101 || env.Message == "" {
				t.Fatalf("invalid target %s status=%d code=%d msg=%q raw=%s", tc.path, status, env.Code, env.Message, raw)
			}
		}
		orphan := h.createUser("p4-orphan-group", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		if err := h.db.Model(&model.User{}).Where("id = ?", orphan.Id).Update("group_id", 999999).Error; err != nil {
			t.Fatal(err)
		}
		beforeAudits := p6bCountRows(t, h, &model.ServerAudit{})
		_, env, raw = h.adminCall("global-admin", http.MethodPost, "/api/admin/group/delete", `{"id":999999}`)
		if env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("missing delete code=%d msg=%q raw=%s", env.Code, env.Message, raw)
		}
		if err := service.AllService.GroupService.DeleteInScope(service.GlobalScope(), 999999, h.globalAdmin); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("service missing delete error = %v, want not found", err)
		}
		var orphanStored model.User
		if err := h.db.First(&orphanStored, orphan.Id).Error; err != nil || orphanStored.GroupId != 999999 {
			t.Fatalf("missing delete mutated user group = %+v err=%v", orphanStored, err)
		}
		if p6bCountRows(t, h, &model.ServerAudit{}) != beforeAudits {
			t.Fatal("missing delete wrote an audit entry")
		}
		p6PeerMustOK(t, h, "global-admin", http.MethodPost, "/api/admin/group/delete",
			fmt.Sprintf(`{"id":%d}`, createdB.Id))
		if err := h.db.First(&model.Group{}, createdB.Id).Error; err == nil {
			t.Fatal("global delete kept group B")
		}
		audits := h.auditRows(h.orgB.Id, model.ServerAuditActionAccessGroupDelete)
		if len(audits) != 1 || audits[0].ObjectId != fmt.Sprint(createdB.Id) {
			t.Fatalf("group delete audit = %+v", audits)
		}
	})
	t.Run("flag off", func(t *testing.T) {
		h := newP4Harness(t, false)
		if err := h.db.AutoMigrate(&model.UserGroupRule{}); err != nil {
			t.Fatal(err)
		}
		_, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/group/create", `{"name":"off-denied"}`)
		if env.Code != 403 {
			t.Fatalf("flag-off org_admin group create code=%d raw=%s, want 403", env.Code, raw)
		}
		p6PeerMustOK(t, h, "global-admin", http.MethodPost, "/api/admin/group/create", `{"name":"Legacy Group","type":2}`)
		var legacy model.Group
		if err := h.db.Where("name = ?", "Legacy Group").First(&legacy).Error; err != nil || legacy.OrganizationId != 0 {
			t.Fatalf("flag-off created group = %+v err=%v", legacy, err)
		}
		p6PeerMustOK(t, h, "global-admin", http.MethodPost, "/api/admin/group/update",
			fmt.Sprintf(`{"id":%d,"name":"Legacy Group Renamed","type":1}`, legacy.Id))
		var updated model.Group
		if err := h.db.First(&updated, legacy.Id).Error; err != nil ||
			updated.Name != "Legacy Group Renamed" || updated.Type != model.GroupTypeDefault || updated.OrganizationId != 0 {
			t.Fatalf("flag-off updated group = %+v err=%v", updated, err)
		}
		p6PeerMustOK(t, h, "global-admin", http.MethodPost, "/api/admin/group/delete",
			fmt.Sprintf(`{"id":%d}`, legacy.Id))
		if err := h.db.First(&model.Group{}, legacy.Id).Error; err == nil {
			t.Fatal("flag-off delete kept group")
		}
		audits := h.auditRows(0, model.ServerAuditActionAccessGroupDelete)
		if len(audits) != 1 || audits[0].ObjectId != fmt.Sprint(legacy.Id) {
			t.Fatalf("flag-off delete audit = %+v", audits)
		}
	})
}

func TestP6bDeviceGroupUpdateDisabledOrganization(t *testing.T) {
	h := newP4Harness(t, true)
	disabledGroup := h.addDeviceGroup(h.orgDisabled.Id, "P6b Disabled Org Group")
	_, env, raw := h.adminCall("global-admin", http.MethodPost, "/api/admin/device_group/update",
		fmt.Sprintf(`{"id":%d,"name":"renamed"}`, disabledGroup.Id))
	if env.Code != 403 || env.Message != "No access" {
		t.Fatalf("disabled org update code=%d msg=%q raw=%s, want 403", env.Code, env.Message, raw)
	}
	var stored model.DeviceGroup
	if err := h.db.First(&stored, disabledGroup.Id).Error; err != nil || stored.Name != disabledGroup.Name {
		t.Fatalf("disabled org update changed row = %+v err=%v", stored, err)
	}
}
