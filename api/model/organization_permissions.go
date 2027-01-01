package model

// OrgPermission names one implemented organization portal permission. Future
// surfaces add constants here only when their routes exist; reserved names are
// intentionally absent so no role can be granted an unimplemented capability.
type OrgPermission string

const (
	OrgPermissionRead               OrgPermission = "org.read"
	OrgPermissionLicenseRead        OrgPermission = "org.license.read"
	OrgPermissionUsersRead          OrgPermission = "org.users.read"
	OrgPermissionUsersCreate        OrgPermission = "org.users.create"
	OrgPermissionUsersUpdate        OrgPermission = "org.users.update"
	OrgPermissionUsersDelete        OrgPermission = "org.users.delete"
	OrgPermissionUsersPasswordReset OrgPermission = "org.users.password_reset"
	OrgPermissionRolesAssign        OrgPermission = "org.roles.assign"
	OrgPermissionDevicesRead        OrgPermission = "org.devices.read"
	OrgPermissionDevicesUpdate      OrgPermission = "org.devices.update"
	OrgPermissionDevicesAssign      OrgPermission = "org.devices.assign"
	OrgPermissionDevicesDelete      OrgPermission = "org.devices.delete"
	OrgPermissionGroupsRead         OrgPermission = "org.groups.read"
	OrgPermissionGroupsManage       OrgPermission = "org.groups.manage"
	OrgPermissionAuditRead          OrgPermission = "org.audit.read"
)

// allOrgPermissions is the canonical order of every implemented permission.
// org_admin always receives this complete set.
var allOrgPermissions = []OrgPermission{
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

// orgRolePermissionMap is the single source of truth for delegated organization
// roles. org_admin is defined as allOrgPermissions; org_member and unknown or
// empty roles hold no permissions.
var orgRolePermissionMap = map[string][]OrgPermission{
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
}

// orgRoutePermissions maps the organization portal console route names to the
// permission that unlocks each route. Every Org* route name is listed here.
var orgRoutePermissions = map[string]OrgPermission{
	"OrgHome":         OrgPermissionRead,
	"OrgUsers":        OrgPermissionUsersRead,
	"OrgUserAdd":      OrgPermissionUsersCreate,
	"OrgUserEdit":     OrgPermissionUsersUpdate,
	"OrgLicense":      OrgPermissionLicenseRead,
	"OrgAudit":        OrgPermissionAuditRead,
	"OrgDevices":      OrgPermissionDevicesRead,
	"OrgDeviceGroups": OrgPermissionGroupsRead,
}

// OrgPermissions returns the permissions held by role in canonical order. The
// result is always a fresh slice; unknown, empty, org_member and global roles
// hold no organization permissions.
func OrgPermissions(role string) []OrgPermission {
	switch role {
	case OrgRoleAdmin:
		return append([]OrgPermission{}, allOrgPermissions...)
	case OrgRoleOperator, OrgRoleAuditor, OrgRoleMember:
		return append([]OrgPermission{}, orgRolePermissionMap[role]...)
	default:
		return []OrgPermission{}
	}
}

// HasOrgPermission reports whether role holds the given permission.
func HasOrgPermission(role string, permission OrgPermission) bool {
	for _, held := range OrgPermissions(role) {
		if held == permission {
			return true
		}
	}
	return false
}

// OrgPermissionStrings returns the permission names held by role in canonical
// order as a fresh slice. It is the payload projection of OrgPermissions.
func OrgPermissionStrings(role string) []string {
	permissions := OrgPermissions(role)
	names := make([]string, len(permissions))
	for i, permission := range permissions {
		names[i] = string(permission)
	}
	return names
}

// AssignableOrgRoles returns the roles that actorRole may assign in canonical
// order. An actor must hold org.roles.assign and every permission of the
// target role; global administrators handle their wider assignment rule at
// the payload/service boundary. The result is always a fresh slice.
func AssignableOrgRoles(actorRole string) []string {
	assignable := make([]string, 0, len(orgRoleOrder))
	if !HasOrgPermission(actorRole, OrgPermissionRolesAssign) {
		return assignable
	}
	for _, targetRole := range orgRoleOrder {
		if orgRolePermissionsCover(actorRole, targetRole) {
			assignable = append(assignable, targetRole)
		}
	}
	return assignable
}

// orgRolePermissionsCover reports whether every permission of targetRole is
// also held by actorRole.
func orgRolePermissionsCover(actorRole, targetRole string) bool {
	for _, required := range OrgPermissions(targetRole) {
		if !HasOrgPermission(actorRole, required) {
			return false
		}
	}
	return true
}

// OrgRoutePermissions returns a fresh copy of the organization portal route
// name to permission mapping.
func OrgRoutePermissions() map[string]OrgPermission {
	routes := make(map[string]OrgPermission, len(orgRoutePermissions))
	for name, permission := range orgRoutePermissions {
		routes[name] = permission
	}
	return routes
}
