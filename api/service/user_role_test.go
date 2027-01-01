package service

import (
	"slices"
	"strings"
	"testing"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

func TestRoleNormalization(t *testing.T) {
	us := &UserService{}
	for _, tc := range []struct {
		name  string
		user  *model.User
		want  model.Role
		admin bool
	}{
		{"nil user", nil, model.RoleSelfService, false},
		{"empty role", &model.User{}, model.RoleSelfService, false},
		{"unknown role", &model.User{Role: model.Role("owner")}, model.RoleSelfService, false},
		{"self-service", &model.User{Role: model.RoleSelfService}, model.RoleSelfService, false},
		{"operator", &model.User{Role: model.RoleOperator}, model.RoleOperator, false},
		{"auditor", &model.User{Role: model.RoleAuditor}, model.RoleAuditor, false},
		{"admin", &model.User{Role: model.RoleAdmin}, model.RoleAdmin, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := us.Role(tc.user); got != tc.want {
				t.Fatalf("Role() = %q, want %q", got, tc.want)
			}
			if got := us.IsAdmin(tc.user); got != tc.admin {
				t.Fatalf("IsAdmin() = %t, want %t", got, tc.admin)
			}
		})
	}
	if !us.HasRole(&model.User{Role: model.RoleOperator}, model.RoleAdmin, model.RoleOperator) {
		t.Fatal("HasRole() rejected a listed role")
	}
	if us.HasRole(&model.User{Role: model.RoleOperator}, model.RoleAdmin, model.RoleAuditor) {
		t.Fatal("HasRole() accepted an unlisted role")
	}
	if us.HasRole(nil, model.RoleSelfService) {
		t.Fatal("HasRole() treated a missing account as self-service for an explicit check")
	}
}

func TestRouteNamesForRole(t *testing.T) {
	selfService := model.RouteNamesForRole(model.RoleSelfService)
	if len(selfService) == 0 {
		t.Fatal("self-service has no console routes")
	}
	for _, role := range []model.Role{"", model.Role("owner")} {
		if got := model.RouteNamesForRole(role); !slices.Equal(got, selfService) {
			t.Fatalf("role %q routes = %v, want the self-service fallback %v", role, got, selfService)
		}
	}
	if got := model.RouteNamesForRole(model.RoleAdmin); !slices.Equal(got, []string{"*"}) {
		t.Fatalf("admin routes = %v, want [*]", got)
	}
	// Representative routes that only the administrator role may open. The
	// operator and auditor projections must never contain one of them.
	adminOnly := []string{
		"UserList", "ServerConfig", "ServerCmd", "AccessControl", "UserToken",
		"GithubBuildSettings", "CustomClientBuilds", "ServerLicense",
	}
	for _, tc := range []struct {
		role  model.Role
		extra []string
	}{
		{model.RoleOperator, []string{"DashboardHome", "Peer", "DeviceGroup", "UserAddressBookName", "UserAddressBook", "UserTag", "DeviceToken", "ServerMetrics", "LoginLog"}},
		{model.RoleAuditor, []string{"DashboardHome", "LoginLog", "AuditConn", "AuditFile", "ShareRecord", "ServerMetrics"}},
	} {
		got := model.RouteNamesForRole(tc.role)
		for _, name := range selfService {
			if !slices.Contains(got, name) {
				t.Fatalf("%s routes %v lost self-service route %q", tc.role, got, name)
			}
		}
		for _, name := range tc.extra {
			if !slices.Contains(got, name) {
				t.Fatalf("%s routes %v missing %q", tc.role, got, name)
			}
		}
		for _, name := range adminOnly {
			if slices.Contains(got, name) {
				t.Fatalf("%s routes %v include admin-only %q", tc.role, got, name)
			}
		}
	}
	// Self-service is the personal surface only.
	for _, name := range selfService {
		if !strings.HasPrefix(name, "My") {
			t.Fatalf("self-service routes %v include non-personal %q", selfService, name)
		}
	}
	// Every call returns an independent slice: mutating one must never change
	// another caller's view or the package-level base list.
	first := model.RouteNamesForRole(model.RoleOperator)
	second := model.RouteNamesForRole(model.RoleOperator)
	first[0] = "mutated"
	if second[0] == "mutated" || model.RouteNamesForRole(model.RoleSelfService)[0] == "mutated" {
		t.Fatal("route-name lists share backing storage")
	}
}

func TestRouteNamesForPrincipal(t *testing.T) {
	selfService := model.RouteNamesForRole(model.RoleSelfService)
	orgPortal := []string{"OrgHome", "OrgUsers", "OrgUserAdd", "OrgUserEdit", "OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups"}
	wantOrgAdmin := append(append([]string{}, selfService...), orgPortal...)
	wantOrgOperator := append(append([]string{}, selfService...), "OrgHome", "OrgUsers", "OrgLicense", "OrgDevices", "OrgDeviceGroups")
	wantOrgAuditor := append(append([]string{}, selfService...), "OrgHome", "OrgUsers", "OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups")
	for _, role := range []model.Role{"", "owner", model.RoleSelfService, model.RoleAdmin, model.RoleOperator, model.RoleAuditor} {
		for _, orgRole := range []string{"", model.OrgRoleAdmin, model.OrgRoleOperator, model.OrgRoleAuditor, model.OrgRoleMember, "owner"} {
			if got, want := model.RouteNamesForPrincipal(role, orgRole, false), model.RouteNamesForRole(role); !slices.Equal(got, want) {
				t.Fatalf("flag off role=%q orgRole=%q routes=%v, want legacy %v", role, orgRole, got, want)
			}
		}
	}
	for _, tc := range []struct {
		role    model.Role
		orgRole string
		want    []string
	}{
		{model.RoleAdmin, model.OrgRoleAdmin, []string{"*"}},
		{model.RoleOperator, model.OrgRoleAdmin, model.RouteNamesForRole(model.RoleOperator)},
		{model.RoleAuditor, model.OrgRoleAdmin, model.RouteNamesForRole(model.RoleAuditor)},
		{model.RoleSelfService, model.OrgRoleAdmin, wantOrgAdmin},
		{model.RoleSelfService, model.OrgRoleOperator, wantOrgOperator},
		{model.RoleSelfService, model.OrgRoleAuditor, wantOrgAuditor},
		{model.RoleSelfService, model.OrgRoleMember, selfService},
		{model.RoleSelfService, "", selfService},
		{model.RoleSelfService, "owner", selfService},
		{"", model.OrgRoleAdmin, selfService},
		{"owner", model.OrgRoleAdmin, selfService},
	} {
		if got := model.RouteNamesForPrincipal(tc.role, tc.orgRole, true); !slices.Equal(got, tc.want) {
			t.Fatalf("flag on role=%q orgRole=%q routes=%v, want %v", tc.role, tc.orgRole, got, tc.want)
		}
	}
	if slices.ContainsFunc(wantOrgAdmin, func(name string) bool {
		return !strings.HasPrefix(name, "My") && !strings.HasPrefix(name, "Org")
	}) {
		t.Fatalf("org_admin routes include a global route: %v", wantOrgAdmin)
	}
	for _, role := range []model.Role{model.RoleOperator, model.RoleAuditor} {
		if slices.ContainsFunc(model.RouteNamesForPrincipal(role, model.OrgRoleAdmin, true), func(name string) bool {
			return strings.HasPrefix(name, "Org")
		}) {
			t.Fatalf("%s routes include an organization route", role)
		}
	}
	first := model.RouteNamesForPrincipal(model.RoleSelfService, model.OrgRoleAdmin, true)
	second := model.RouteNamesForPrincipal(model.RoleSelfService, model.OrgRoleAdmin, true)
	member := model.RouteNamesForPrincipal(model.RoleSelfService, model.OrgRoleMember, true)
	first[0], first[len(first)-1], member[0] = "mutated", "mutated-org", "mutated-member"
	again := model.RouteNamesForPrincipal(model.RoleSelfService, model.OrgRoleAdmin, true)
	if second[0] == "mutated" || slices.Contains(second, "mutated-org") || again[0] == "mutated" || slices.Contains(again, "mutated-org") {
		t.Fatal("principal route-name lists share backing storage")
	}
	if model.RouteNamesForPrincipal(model.RoleSelfService, model.OrgRoleMember, true)[0] == "mutated-member" ||
		slices.Contains(model.RouteNamesForRole(model.RoleSelfService), "mutated-member") {
		t.Fatal("self-service principal route-name lists share backing storage")
	}
}

func TestUserServiceRouteNamesUsesPrincipalProjection(t *testing.T) {
	previousConfig, previousGlobal := Config, global.Config
	t.Cleanup(func() { Config, global.Config = previousConfig, previousGlobal })
	us := &UserService{}
	selfService := model.RouteNamesForRole(model.RoleSelfService)
	orgAdmin := &model.User{Role: model.RoleSelfService, OrganizationId: 7, OrgRole: model.OrgRoleAdmin}
	orgAdminRoutes := append(append([]string{}, selfService...), "OrgHome", "OrgUsers", "OrgUserAdd", "OrgUserEdit", "OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups")
	orgOperator := &model.User{Role: model.RoleSelfService, OrganizationId: 7, OrgRole: model.OrgRoleOperator}
	orgOperatorRoutes := append(append([]string{}, selfService...), "OrgHome", "OrgUsers", "OrgLicense", "OrgDevices", "OrgDeviceGroups")
	orgAuditor := &model.User{Role: model.RoleSelfService, OrganizationId: 7, OrgRole: model.OrgRoleAuditor}
	orgAuditorRoutes := append(append([]string{}, selfService...), "OrgHome", "OrgUsers", "OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups")
	for _, tc := range []struct {
		enabled bool
		user    *model.User
		want    []string
	}{
		{false, nil, selfService},
		{false, orgAdmin, selfService},
		{true, nil, selfService},
		{true, orgAdmin, orgAdminRoutes},
		{true, orgOperator, orgOperatorRoutes},
		{true, orgAuditor, orgAuditorRoutes},
		{true, &model.User{Role: model.RoleSelfService, OrganizationId: 7, OrgRole: model.OrgRoleMember}, selfService},
		{true, &model.User{Role: model.RoleAdmin}, []string{"*"}},
	} {
		Config = &config.Config{App: config.App{OrganizationsEnabled: tc.enabled}}
		global.Config = config.Config{App: config.App{OrganizationsEnabled: tc.enabled}}
		if got := us.RouteNames(tc.user); !slices.Equal(got, tc.want) {
			t.Fatalf("enabled=%v user=%+v routes=%v, want %v", tc.enabled, tc.user, got, tc.want)
		}
	}
}
