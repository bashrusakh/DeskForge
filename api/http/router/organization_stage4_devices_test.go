package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/routeclass"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestStage4DeviceRoutesOrgBoundary(t *testing.T) {
	h := newOrgStage4Harness(t, true)
	service.AllService.DeviceDeploymentService = &service.DeviceDeploymentService{}
	orgA := h.createOrg("Alpha", 0)
	orgB := h.createOrg("Beta", 0)
	defaultA, _ := h.orgGroups(orgA.Id)
	defaultB, _ := h.orgGroups(orgB.Id)
	ownerA1 := h.createUserInGroup("a-owner-1", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	ownerA2 := h.createUserInGroup("a-owner-2", model.RoleSelfService, orgA.Id, model.OrgRoleMember, defaultA.Id)
	ownerB := h.createUserInGroup("b-owner", model.RoleSelfService, orgB.Id, model.OrgRoleMember, defaultB.Id)
	user0 := h.createUserInGroup("zero-user", model.RoleSelfService, 0, "", 0)
	tokenAdmin := h.createUserInGroup("device-token-admin", model.RoleAdmin, 0, "", 0)
	groupA1 := h.addDeviceGroup(orgA.Id, "A One")
	groupA2 := h.addDeviceGroup(orgA.Id, "A Two")
	groupB := h.addDeviceGroup(orgB.Id, "B Devices")
	lookup := &deployRouterLookup{registrations: map[string]service.PeerRegistration{}}
	service.AllService.PeerService.ClaimLookup = lookup

	tokenFor := func(scope service.Scope, name string) (uint, string) {
		token, secret, err := service.AllService.DeviceTokenService.CreateForScope(
			scope, name, []string{model.DeviceTokenScopeDevicesWrite}, 0, tokenAdmin)
		if err != nil {
			t.Fatalf("create token %s: %v", name, err)
		}
		return token.Id, secret
	}
	_, secretA := tokenFor(service.Scope{OrgId: orgA.Id}, "org-a")
	_, secretB := tokenFor(service.Scope{OrgId: orgB.Id}, "org-b")
	_, secret0 := tokenFor(service.GlobalScope(), "org-zero")

	addPeer := func(id string, ownerID, groupID uint, assignment int, seed byte) *model.Peer {
		guid := fmt.Sprintf("%032x", 0x5100+int(seed))
		peer := &model.Peer{
			Id: id, Uuid: deployTestUuid(seed), Guid: &guid,
			MatchState: model.PeerMatchStateMatched,
			UserId:     ownerID, GroupId: groupID, AssignmentState: assignment,
		}
		if err := h.db.Create(peer).Error; err != nil {
			t.Fatalf("create peer %s: %v", id, err)
		}
		lookup.registrations[id] = service.PeerRegistration{
			Guid: guid, Id: id, Uuid: deployTestUuidHex(seed), Pk: deployTestPkHex(seed),
		}
		return peer
	}
	addPeer("peer-a", ownerA1.Id, groupA1.Id, model.PeerAssignmentStateVerified, 0x41)
	addPeer("peer-b", ownerB.Id, groupB.Id, model.PeerAssignmentStateVerified, 0x42)
	addPeer("peer-zero", 0, 0, model.PeerAssignmentStateNone, 0x43)
	now := time.Now()
	if err := h.db.Create(&model.DeviceDeployment{
		Id: "peer-zero", OrganizationId: 0, ConsumedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}

	post := func(secret, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.RemoteAddr = "203.0.113.88:4567"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		h.engine.ServeHTTP(rec, req)
		return rec
	}
	expectCLI := func(rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		if rec.Code != http.StatusOK || rec.Body.String() != want ||
			!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
			t.Fatalf("cli = HTTP %d ct=%q body=%q, want 200 plain %q",
				rec.Code, rec.Header().Get("Content-Type"), rec.Body.String(), want)
		}
	}
	expectDeploy := func(rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		if rec.Code != http.StatusOK || rec.Body.String() != `{"result":"`+want+`"}` {
			t.Fatalf("deploy = HTTP %d body=%q, want 200 result %q", rec.Code, rec.Body.String(), want)
		}
	}
	loadPeer := func(id string, rowID uint) model.Peer {
		t.Helper()
		var peer model.Peer
		if err := h.db.Where("row_id = ?", rowID).First(&peer).Error; err != nil {
			t.Fatalf("load peer %s: %v", id, err)
		}
		return peer
	}

	// Same-organization CLI assignment through the real route updates the peer
	// and audits the token organization.
	peerA := &model.Peer{}
	if err := h.db.Where("id = ?", "peer-a").First(peerA).Error; err != nil {
		t.Fatal(err)
	}
	expectCLI(post(secretA, "/api/devices/cli",
		`{"id":"peer-a","uuid":"`+deployTestUuid(0x41)+`","user_name":"a-owner-2","device_group_name":"A Two"}`),
		"user_name: assigned\ndevice_group_name: assigned\n")
	saved := loadPeer("peer-a", peerA.RowId)
	if saved.UserId != ownerA2.Id || saved.GroupId != groupA2.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("same-org CLI peer = %+v", saved)
	}
	var cliAudit model.ServerAudit
	if err := h.db.Where("action = ?", model.ServerAuditActionDeviceCli).Order("id desc").First(&cliAudit).Error; err != nil ||
		cliAudit.OrganizationId != orgA.Id {
		t.Fatalf("same-org CLI audit = %+v err=%v", cliAudit, err)
	}

	// Foreign peer, user and group targets keep the stock answer shape and
	// write nothing to the peer.
	peerB := &model.Peer{}
	if err := h.db.Where("id = ?", "peer-b").First(peerB).Error; err != nil {
		t.Fatal(err)
	}
	peerBBefore := loadPeer("peer-b", peerB.RowId)
	expectCLI(post(secretA, "/api/devices/cli",
		`{"id":"peer-b","uuid":"`+deployTestUuid(0x42)+`","note":"cross"}`),
		"device: registration not found\nnote: aborted\n")
	if after := loadPeer("peer-b", peerB.RowId); after.Note != peerBBefore.Note || after.UserId != peerBBefore.UserId {
		t.Fatalf("foreign peer changed: %+v, before %+v", after, peerBBefore)
	}
	peerABefore := loadPeer("peer-a", peerA.RowId)
	for _, tc := range []struct{ body, want string }{
		{`{"id":"peer-a","uuid":"` + deployTestUuid(0x41) + `","user_name":"b-owner","note":"cross-user"}`,
			"user_name: user not found\nnote: aborted\n"},
		{`{"id":"peer-a","uuid":"` + deployTestUuid(0x41) + `","device_group_name":"B Devices","note":"cross-group"}`,
			"device_group_name: device group not found\nnote: aborted\n"},
	} {
		expectCLI(post(secretA, "/api/devices/cli", tc.body), tc.want)
	}
	if after := loadPeer("peer-a", peerA.RowId); after.UserId != peerABefore.UserId ||
		after.GroupId != peerABefore.GroupId || after.Note != peerABefore.Note {
		t.Fatalf("foreign user/group target changed peer: %+v, before %+v", after, peerABefore)
	}

	// An unowned device (including an old consumed org0 deployment row) needs
	// a nonzero-organization receipt; an org0 token grants no org claim right.
	peerZero := &model.Peer{}
	if err := h.db.Where("id = ?", "peer-zero").First(peerZero).Error; err != nil {
		t.Fatal(err)
	}
	expectCLI(post(secret0, "/api/devices/cli",
		fmt.Sprintf(`{"id":"peer-zero","uuid":%q,"user_name":%q}`, deployTestUuid(0x43), user0.Username)),
		"device: registration not found\nuser_name: aborted\n")
	if after := loadPeer("peer-zero", peerZero.RowId); after.UserId != 0 ||
		after.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("legacy org0 CLI peer = %+v", after)
	}
	expectCLI(post(secret0, "/api/devices/cli",
		`{"id":"peer-a","uuid":"`+deployTestUuid(0x41)+`","note":"zero-cross"}`),
		"device: registration not found\nnote: aborted\n")
	if after := loadPeer("peer-a", peerA.RowId); after.Note != peerABefore.Note {
		t.Fatalf("legacy org0 token changed org peer: %+v", after)
	}

	// Deploy answers the exact JSON result codes for same/foreign org peers.
	expectDeploy(post(secretA, "/api/devices/deploy",
		`{"id":"peer-a","uuid":"`+deployTestUuid(0x41)+`","pk":"`+deployTestPk(0x41)+`"}`), "OK")
	expectDeploy(post(secretA, "/api/devices/deploy",
		`{"id":"peer-b","uuid":"`+deployTestUuid(0x42)+`","pk":"`+deployTestPk(0x42)+`"}`), "ID_TAKEN")
	expectDeploy(post(secret0, "/api/devices/deploy",
		`{"id":"peer-a","uuid":"`+deployTestUuid(0x41)+`","pk":"`+deployTestPk(0x41)+`"}`), "ID_TAKEN")
	expectDeploy(post(secretA, "/api/devices/deploy",
		`{"id":"peer-new-off","uuid":"`+deployTestUuid(0x45)+`","pk":"`+deployTestPk(0x45)+`"}`), "NOT_ENABLED")
	var deployments int64
	if err := h.db.Model(&model.DeviceDeployment{}).Where("id IN ?", []string{"peer-b", "peer-new-off"}).Count(&deployments).Error; err != nil || deployments != 0 {
		t.Fatalf("denied/disabled deploy created %d rows err=%v", deployments, err)
	}

	// With deployment policy on, an org-bound deployment is written for its
	// organization and cannot be replaced by another organization or org0.
	if err := h.db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, RequireDeployment: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	expectDeploy(post(secretA, "/api/devices/deploy",
		`{"id":"peer-new","uuid":"`+deployTestUuid(0x46)+`","pk":"`+deployTestPk(0x46)+`"}`), "OK")
	var deployment model.DeviceDeployment
	if err := h.db.Where("id = ?", "peer-new").First(&deployment).Error; err != nil ||
		deployment.OrganizationId != orgA.Id {
		t.Fatalf("org-bound deployment = %+v err=%v", deployment, err)
	}
	expectDeploy(post(secretB, "/api/devices/deploy",
		`{"id":"peer-new","uuid":"`+deployTestUuid(0x46)+`","pk":"`+deployTestPk(0x46)+`"}`), "ID_TAKEN")
	expectDeploy(post(secret0, "/api/devices/deploy",
		`{"id":"peer-new-zero","uuid":"`+deployTestUuid(0x47)+`","pk":"`+deployTestPk(0x47)+`"}`), "OK")
	deployment = model.DeviceDeployment{}
	if err := h.db.Where("id = ?", "peer-new-zero").First(&deployment).Error; err != nil ||
		deployment.OrganizationId != 0 {
		t.Fatalf("legacy org0 deployment = %+v err=%v", deployment, err)
	}

	// Disabling the token's organization invalidates the credential at the
	// authentication boundary with the stock 401 shape.
	h.setOrgStatus(orgA.Id, model.OrganizationStatusDisabled)
	for _, path := range []string{"/api/devices/cli", "/api/devices/deploy"} {
		rec := post(secretA, path, `{"id":"peer-a","uuid":"`+deployTestUuid(0x41)+`"}`)
		var answer map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		if rec.Code != http.StatusUnauthorized || answer["error"] != "Unauthorized" {
			t.Fatalf("disabled org %s = HTTP %d %s, want 401 Unauthorized", path, rec.Code, rec.Body.String())
		}
	}
}

func TestStage4OrgBoundDeviceTokenShadow(t *testing.T) {
	h := newOrgStage4Harness(t, true)
	service.AllService.DeviceDeploymentService = &service.DeviceDeploymentService{}
	org := h.createOrg("Shadow Org", 0)
	admin := h.createUserInGroup("shadow-token-admin", model.RoleAdmin, 0, "", 0)
	_, orgSecret, err := service.AllService.DeviceTokenService.CreateForScope(
		service.Scope{OrgId: org.Id}, "shadow-org",
		[]string{model.DeviceTokenScopeDevicesWrite}, 0, admin)
	if err != nil {
		t.Fatalf("create org token: %v", err)
	}
	_, zeroSecret, err := service.AllService.DeviceTokenService.CreateForScope(
		service.GlobalScope(), "shadow-zero",
		[]string{model.DeviceTokenScopeDevicesWrite}, 0, admin)
	if err != nil {
		t.Fatalf("create zero token: %v", err)
	}
	global.Config.App.OrganizationsEnabled = false
	middleware.ResetOrganizationShadow()
	t.Cleanup(middleware.ResetOrganizationShadow)
	h.logBuf.Reset()
	for _, secret := range []string{orgSecret, zeroSecret} {
		req := httptest.NewRequest(http.MethodPost, "/api/devices/cli", strings.NewReader("{"))
		req.RemoteAddr = "203.0.113.91:4567"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		h.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "error: invalid request\n" {
			t.Fatalf("shadow cli = HTTP %d %q", rec.Code, rec.Body.String())
		}
	}
	snapshot := middleware.OrganizationShadowSnapshot()
	if snapshot.Requests != 2 || snapshot.RowsWouldFilter != 0 ||
		snapshot.RoutesWithoutScope != 0 || snapshot.UnexpectedDivergences != 0 {
		t.Fatalf("shadow snapshot = %+v", snapshot)
	}
	kinds := map[string]uint64{}
	for _, cell := range snapshot.Cells {
		if cell.RouteClass != string(routeclass.ClassDeviceToken) ||
			cell.Route != "POST /api/devices/cli" || cell.Requests != 1 ||
			cell.RowsWouldFilter != 0 || cell.UnexpectedDivergences != 0 {
			t.Fatalf("shadow cell = %+v", cell)
		}
		kinds[cell.ScopeKind]++
	}
	if kinds[service.ScopeKindOrg] != 1 || kinds[service.ScopeKindNone] != 1 {
		t.Fatalf("shadow scope kinds = %v, want one org and one none", kinds)
	}
	output := h.logBuf.String()
	for _, want := range []string{
		"organization shadow", "route_class=device-token", "scope_kind=org",
		"scope_kind=none", `route="POST /api/devices/cli"`, "rows_would_filter=0",
		"routes_without_scope=0", "unexpected_divergences=0",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("shadow log missing %q: %s", want, output)
		}
	}
	for _, leaked := range []string{orgSecret, zeroSecret, "Shadow Org"} {
		if strings.Contains(output, leaked) {
			t.Fatalf("shadow log leaked %q: %s", leaked, output)
		}
	}
}
