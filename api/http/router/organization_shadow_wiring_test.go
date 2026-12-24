package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/routeclass"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// TestOrganizationShadowProductionServiceWiring proves shadow classification
// works with service.New's production service graph, where embedded user and
// device-token service pointers are nil and accessed receiver-independently.
func TestOrganizationShadowProductionServiceWiring(t *testing.T) {
	h := newOrgHarness(t, false)
	if err := h.db.AutoMigrate(&model.DeviceApiToken{}); err != nil {
		t.Fatalf("migrate device tokens: %v", err)
	}
	DeviceBind(h.engine.Group("/api"))
	org := h.createOrg("SensitiveOrgName", 3)
	orgAdmin := h.createUser("sensitive-username", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdmin, "secret-org-admin-token")
	admin := h.createUser("global-admin-secret-name", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "global-admin-secret-token")

	previousLock := service.Lock
	t.Cleanup(func() { service.Lock = previousLock })
	service.New(&global.Config, h.db, global.Logger, global.Jwt, nil)
	if service.AllService == nil || service.AllService.UserService != nil || service.AllService.DeviceTokenService != nil {
		t.Fatalf("service.New wiring = %+v, want nil embedded user/device-token pointers", service.AllService)
	}
	const deviceTokenName = "sensitive-device-token-name"
	deviceToken, deviceSecret, err := service.AllService.DeviceTokenService.Create(
		deviceTokenName, []string{model.DeviceTokenScopeDevicesWrite}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create device token: %v", err)
	}

	middleware.ResetOrganizationShadow()
	t.Cleanup(middleware.ResetOrganizationShadow)
	h.logBuf.Reset()
	h.mustOK("secret-org-admin-token", http.MethodGet, "/api/admin/user/current?query_secret=QUERY_SECRET", "", nil)
	h.mustOK("global-admin-secret-token", http.MethodGet, "/api/admin/user/current", "", nil)
	request := httptest.NewRequest(http.MethodPost, "/api/devices/cli?query_secret=QUERY_SECRET", strings.NewReader("{"))
	request.RemoteAddr = "203.0.113.77:4567"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+deviceSecret)
	recorder := httptest.NewRecorder()
	h.engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "invalid request") {
		t.Fatalf("device cli = HTTP %d %q, want invalid-request contract", recorder.Code, recorder.Body.String())
	}

	snapshot := middleware.OrganizationShadowSnapshot()
	if snapshot.Requests != 3 || snapshot.UnexpectedDivergences != 0 ||
		snapshot.RoutesWithoutScope != 0 || snapshot.RowsWouldFilter != 0 {
		t.Fatalf("shadow snapshot = %+v, want three classified requests with zero divergences/rows", snapshot)
	}
	seen := map[string]bool{}
	for _, cell := range snapshot.Cells {
		seen[cell.RouteClass+"|"+cell.ScopeKind+"|"+cell.Route] = true
		if cell.Requests != 1 || cell.RoutesWithoutScope != 0 ||
			cell.UnexpectedDivergences != 0 || cell.RowsWouldFilter != 0 {
			t.Fatalf("unexpected shadow cell counts: %+v", cell)
		}
	}
	for _, want := range []string{
		string(routeclass.ClassPersonal) + "|" + service.ScopeKindOrg + "|GET /api/admin/user/current",
		string(routeclass.ClassPersonal) + "|" + service.ScopeKindGlobal + "|GET /api/admin/user/current",
		string(routeclass.ClassDeviceToken) + "|" + service.ScopeKindNone + "|POST /api/devices/cli",
	} {
		if !seen[want] {
			t.Fatalf("shadow cells = %+v, missing %q", snapshot.Cells, want)
		}
	}
	if len(snapshot.Cells) != 3 || len(seen) != 3 {
		t.Fatalf("shadow cells = %+v, want exactly three classified cells", snapshot.Cells)
	}
	output := h.logBuf.String()
	for _, want := range []string{
		"organization shadow", "route_class=personal", "route_class=device-token",
		"scope_kind=org", "scope_kind=global", "scope_kind=none",
		`route="GET /api/admin/user/current"`, `route="POST /api/devices/cli"`,
		"rows_would_filter=0", "routes_without_scope=0", "unexpected_divergences=0",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("shadow log missing %q: %s", want, output)
		}
	}
	for _, leaked := range []string{
		"SensitiveOrgName", "sensitive-username", "global-admin-secret-name",
		"secret-org-admin-token", "global-admin-secret-token", deviceTokenName,
		deviceSecret, deviceToken.TokenHash, "QUERY_SECRET", "203.0.113.77", "Authorization",
	} {
		if strings.Contains(output, leaked) {
			t.Fatalf("shadow log leaked %q: %s", leaked, output)
		}
	}
}
