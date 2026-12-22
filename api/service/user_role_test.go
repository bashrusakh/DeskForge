package service

import (
	"slices"
	"strings"
	"testing"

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
