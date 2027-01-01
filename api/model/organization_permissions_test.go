package model

import (
	"slices"
	"testing"
)

func TestOrgPermissionCatalogAndRoleMapping(t *testing.T) {
	wantAll := []OrgPermission{
		OrgPermissionRead,
		OrgPermissionLicenseRead,
		OrgPermissionUsersRead,
		OrgPermissionUsersCreate,
		OrgPermissionUsersUpdate,
		OrgPermissionUsersDelete,
		OrgPermissionUsersPasswordReset,
		OrgPermissionRolesAssign,
		OrgPermissionDevicesRead,
		OrgPermissionDevicesUpdate,
		OrgPermissionDevicesAssign,
		OrgPermissionDevicesDelete,
		OrgPermissionGroupsRead,
		OrgPermissionGroupsManage,
		OrgPermissionAuditRead,
	}
	if len(wantAll) != 15 || !slices.Equal(allOrgPermissions, wantAll) {
		t.Fatalf("allOrgPermissions = %v, want %v", allOrgPermissions, wantAll)
	}
	seen := map[OrgPermission]bool{}
	for _, permission := range allOrgPermissions {
		if seen[permission] {
			t.Fatalf("duplicate permission %q", permission)
		}
		seen[permission] = true
	}
	for _, reserved := range []OrgPermission{"org.address_book.manage", "org.settings.manage"} {
		if seen[reserved] {
			t.Fatalf("reserved permission %q is implemented", reserved)
		}
	}

	wantByRole := map[string][]OrgPermission{
		OrgRoleAdmin: wantAll,
		OrgRoleOperator: {
			OrgPermissionRead,
			OrgPermissionLicenseRead,
			OrgPermissionUsersRead,
			OrgPermissionDevicesRead,
			OrgPermissionDevicesUpdate,
			OrgPermissionDevicesAssign,
			OrgPermissionDevicesDelete,
			OrgPermissionGroupsRead,
			OrgPermissionGroupsManage,
		},
		OrgRoleAuditor: {
			OrgPermissionRead,
			OrgPermissionLicenseRead,
			OrgPermissionUsersRead,
			OrgPermissionDevicesRead,
			OrgPermissionGroupsRead,
			OrgPermissionAuditRead,
		},
		OrgRoleMember:     {},
		"":                {},
		"owner":           {},
		string(RoleAdmin): {},
	}
	for role, want := range wantByRole {
		got := OrgPermissions(role)
		if !slices.Equal(got, want) {
			t.Fatalf("OrgPermissions(%q) = %v, want %v", role, got, want)
		}
		for _, permission := range wantAll {
			if got := HasOrgPermission(role, permission); got != slices.Contains(want, permission) {
				t.Fatalf("HasOrgPermission(%q, %q) = %t, want %t", role, permission, got, slices.Contains(want, permission))
			}
		}
		names := OrgPermissionStrings(role)
		wantNames := make([]string, len(want))
		for i, permission := range want {
			wantNames[i] = string(permission)
		}
		if !slices.Equal(names, wantNames) {
			t.Fatalf("OrgPermissionStrings(%q) = %v, want %v", role, names, wantNames)
		}
		for _, name := range names {
			if name == "org.address_book.manage" || name == "org.settings.manage" {
				t.Fatalf("role %q was granted reserved permission %q", role, name)
			}
		}
	}

	// Every call returns fresh storage: mutating one result must not affect the
	// next caller or the canonical catalog.
	admin := OrgPermissions(OrgRoleAdmin)
	admin[0] = "mutated"
	if OrgPermissions(OrgRoleAdmin)[0] != OrgPermissionRead || allOrgPermissions[0] != OrgPermissionRead {
		t.Fatal("OrgPermissions shared backing storage")
	}
	names := OrgPermissionStrings(OrgRoleOperator)
	names[0] = "mutated"
	if OrgPermissionStrings(OrgRoleOperator)[0] != string(OrgPermissionRead) {
		t.Fatal("OrgPermissionStrings shared backing storage")
	}
	member := OrgPermissions(OrgRoleMember)
	if member == nil {
		t.Fatal("OrgPermissions returned nil instead of an empty slice")
	}
	_ = append(member, OrgPermissionRead)
	if len(OrgPermissions(OrgRoleMember)) != 0 {
		t.Fatal("empty role permissions share backing storage")
	}
}

func TestOrgRoutePermissionCatalog(t *testing.T) {
	want := map[string]OrgPermission{
		"OrgHome":         OrgPermissionRead,
		"OrgUsers":        OrgPermissionUsersRead,
		"OrgUserAdd":      OrgPermissionUsersCreate,
		"OrgUserEdit":     OrgPermissionUsersUpdate,
		"OrgLicense":      OrgPermissionLicenseRead,
		"OrgAudit":        OrgPermissionAuditRead,
		"OrgDevices":      OrgPermissionDevicesRead,
		"OrgDeviceGroups": OrgPermissionGroupsRead,
	}
	got := OrgRoutePermissions()
	if len(got) != len(want) {
		t.Fatalf("OrgRoutePermissions size = %d, want %d", len(got), len(want))
	}
	for name, permission := range want {
		if got[name] != permission {
			t.Fatalf("route %q permission = %q, want %q", name, got[name], permission)
		}
		if !slices.Contains(orgPortalRouteNames, name) {
			t.Fatalf("route %q is missing from orgPortalRouteNames %v", name, orgPortalRouteNames)
		}
	}
	for _, name := range orgPortalRouteNames {
		if _, ok := got[name]; !ok {
			t.Fatalf("orgPortalRouteNames entry %q has no permission mapping", name)
		}
	}
	got["OrgHome"] = OrgPermissionAuditRead
	got["OrgReserved"] = OrgPermissionRead
	if OrgRoutePermissions()["OrgHome"] != OrgPermissionRead || len(OrgRoutePermissions()) != len(want) {
		t.Fatal("OrgRoutePermissions returned shared map storage")
	}
	for _, route := range []string{"OrgAddressBook", "OrgSettings"} {
		if _, ok := OrgRoutePermissions()[route]; ok {
			t.Fatalf("reserved route %q is mapped", route)
		}
	}
}

func TestOrgRolesAndSeatPolicy(t *testing.T) {
	wantRoles := []string{OrgRoleAdmin, OrgRoleOperator, OrgRoleAuditor, OrgRoleMember}
	roles := OrgRoles()
	if !slices.Equal(roles, wantRoles) {
		t.Fatalf("OrgRoles() = %v, want %v", roles, wantRoles)
	}
	seats := OrgSeatRoles()
	if !slices.Equal(seats, wantRoles) {
		t.Fatalf("OrgSeatRoles() = %v, want %v", seats, wantRoles)
	}
	for _, role := range wantRoles {
		if !ValidOrganizationRole(role) {
			t.Fatalf("ValidOrganizationRole(%q) = false", role)
		}
		if !OrgRoleOccupiesSeat(role) {
			t.Fatalf("OrgRoleOccupiesSeat(%q) = false", role)
		}
		if !slices.Contains(seats, role) {
			t.Fatalf("OrgSeatRoles() missing %q: %v", role, seats)
		}
	}
	for _, role := range []string{"", "owner", "admin"} {
		if ValidOrganizationRole(role) {
			t.Fatalf("ValidOrganizationRole(%q) = true", role)
		}
		if OrgRoleOccupiesSeat(role) {
			t.Fatalf("OrgRoleOccupiesSeat(%q) = true", role)
		}
		if slices.Contains(seats, role) {
			t.Fatalf("OrgSeatRoles() included invalid role %q", role)
		}
	}
	roles[0] = "mutated"
	seats[0] = "mutated"
	if OrgRoles()[0] != OrgRoleAdmin || OrgSeatRoles()[0] != OrgRoleAdmin {
		t.Fatal("organization role lists shared backing storage")
	}
}

func TestOrgAssignableRolesSubsetRule(t *testing.T) {
	allRoles := OrgRoles()
	if got := AssignableOrgRoles(OrgRoleAdmin); !slices.Equal(got, allRoles) {
		t.Fatalf("AssignableOrgRoles(org_admin) = %v, want %v", got, allRoles)
	}
	for _, actor := range []string{OrgRoleOperator, OrgRoleAuditor, OrgRoleMember, "", "owner", string(RoleAdmin)} {
		if got := AssignableOrgRoles(actor); len(got) != 0 {
			t.Fatalf("AssignableOrgRoles(%q) = %v, want empty", actor, got)
		}
	}
	first := AssignableOrgRoles(OrgRoleAdmin)
	first[0] = "mutated"
	if AssignableOrgRoles(OrgRoleAdmin)[0] != OrgRoleAdmin {
		t.Fatal("AssignableOrgRoles shared backing storage")
	}
	for _, target := range allRoles {
		if !orgRolePermissionsCover(OrgRoleAdmin, target) {
			t.Fatalf("org_admin does not cover %q", target)
		}
		if !orgRolePermissionsCover(target, OrgRoleMember) {
			t.Fatalf("%q does not cover permissionless org_member", target)
		}
	}
	if orgRolePermissionsCover(OrgRoleOperator, OrgRoleAuditor) {
		t.Fatal("org_operator should not cover org_auditor permissions")
	}
	if orgRolePermissionsCover(OrgRoleAuditor, OrgRoleOperator) {
		t.Fatal("org_auditor should not cover org_operator permissions")
	}
	if orgRolePermissionsCover(OrgRoleOperator, OrgRoleAdmin) {
		t.Fatal("org_operator should not cover org_admin permissions")
	}
	if orgRolePermissionsCover(OrgRoleAuditor, OrgRoleAdmin) {
		t.Fatal("org_auditor should not cover org_admin permissions")
	}
}

func TestRouteNamesForPrincipalPermissionProjection(t *testing.T) {
	selfService := RouteNamesForRole(RoleSelfService)
	wantOrg := map[string][]string{
		OrgRoleAdmin: {
			"OrgHome", "OrgUsers", "OrgUserAdd", "OrgUserEdit",
			"OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups",
		},
		OrgRoleOperator: {"OrgHome", "OrgUsers", "OrgLicense", "OrgDevices", "OrgDeviceGroups"},
		OrgRoleAuditor:  {"OrgHome", "OrgUsers", "OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups"},
		OrgRoleMember:   {},
		"":              {},
		"owner":         {},
	}
	for orgRole, orgRoutes := range wantOrg {
		want := append(append([]string{}, selfService...), orgRoutes...)
		got := RouteNamesForPrincipal(RoleSelfService, orgRole, true)
		if !slices.Equal(got, want) {
			t.Fatalf("RouteNamesForPrincipal(self-service, %q, true) = %v, want %v", orgRole, got, want)
		}
		if off := RouteNamesForPrincipal(RoleSelfService, orgRole, false); !slices.Equal(off, selfService) {
			t.Fatalf("flag off RouteNamesForPrincipal(self-service, %q) = %v, want %v", orgRole, off, selfService)
		}
	}
	for _, role := range []Role{RoleAdmin, RoleOperator, RoleAuditor} {
		if got := RouteNamesForPrincipal(role, OrgRoleAdmin, true); !slices.Equal(got, RouteNamesForRole(role)) {
			t.Fatalf("global role %q routes = %v, want legacy %v", role, got, RouteNamesForRole(role))
		}
	}
	first := RouteNamesForPrincipal(RoleSelfService, OrgRoleOperator, true)
	first[len(first)-1] = "mutated"
	if slices.Contains(RouteNamesForPrincipal(RoleSelfService, OrgRoleOperator, true), "mutated") {
		t.Fatal("RouteNamesForPrincipal shared backing storage")
	}
	if slices.Contains(RouteNamesForRole(RoleSelfService), "mutated") {
		t.Fatal("RouteNamesForPrincipal mutated the self-service base list")
	}
}
