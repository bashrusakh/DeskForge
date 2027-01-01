package model

// Role is the stored console/API role of an account. It is the only stored
// source of administrative privilege; the native client's is_admin flag is a
// compatibility projection derived from it.
type Role string

const (
	RoleAdmin       Role = "admin"
	RoleOperator    Role = "operator"
	RoleAuditor     Role = "auditor"
	RoleSelfService Role = "self-service"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool {
	switch r {
	case RoleAdmin, RoleOperator, RoleAuditor, RoleSelfService:
		return true
	default:
		return false
	}
}

// IsAdmin reports whether r is exactly the administrator role. An empty or
// unknown role is never admin.
func (r Role) IsAdmin() bool {
	return r == RoleAdmin
}

type User struct {
	IdModel
	Username string `json:"username" gorm:"default:'';not null;uniqueIndex"`
	// UsernameKey is the canonical identity key (v1:<sha256>) of Username,
	// NULL for empty or canonical-colliding usernames. It is internal only.
	UsernameKey *string `json:"-" gorm:"column:username_key;size:72;default:null;uniqueIndex:idx_users_username_key"`
	Email       string  `json:"email" gorm:"default:'';not null;index"`
	// EmailKey is the canonical identity key of Email when the address is
	// eligible for verified-email linking, otherwise NULL. Multiple rows in
	// one organization may share a key (ambiguous fail-closed).
	EmailKey *string `json:"-" gorm:"column:email_key;size:72;default:null;index:idx_users_org_email_key,priority:2"`
	// EmailLinkEligible marks an email that verified providers may link to
	// this account. Old binaries and unconfirmed local edits leave it false.
	EmailLinkEligible bool `json:"-" gorm:"column:email_link_eligible;default:false;not null"`
	// Email	string     	`json:"email" `
	Password       string     `json:"-" gorm:"default:'';not null;"`
	Nickname       string     `json:"nickname" gorm:"default:'';not null;"`
	Avatar         string     `json:"avatar" gorm:"default:'';not null;"`
	GroupId        uint       `json:"group_id" gorm:"default:0;not null;index"`
	Role           Role       `json:"role" gorm:"type:varchar(32);default:'self-service';not null;index"`
	OrganizationId uint       `json:"organization_id" gorm:"column:organization_id;default:0;not null;index:idx_users_org;index:idx_users_org_role,priority:1;index:idx_users_org_status,priority:1;index:idx_users_org_email_key,priority:1;index:idx_users_org_role_status,priority:1"`
	OrgRole        string     `json:"org_role" gorm:"column:org_role;type:varchar(32);default:'';not null;index:idx_users_org_role,priority:2;index:idx_users_org_role_status,priority:2"`
	Status         StatusCode `json:"status" gorm:"default:1;not null;index:idx_users_org_status,priority:2;index:idx_users_org_role_status,priority:3"`
	Remark         string     `json:"remark" gorm:"default:'';not null;"`
	// Account-wide second factor. Secrets and recovery hashes never enter JSON.
	MFASecret       string `json:"-" gorm:"type:text"`
	MFARecovery     string `json:"-" gorm:"type:text"`
	MFALastStep     int64  `json:"-" gorm:"default:0;not null"`
	MFAFailures     int    `json:"-" gorm:"default:0;not null"`
	MFABlockedUntil int64  `json:"-" gorm:"default:0;not null"`
	TimeModel
}

// BeforeSave  email
//func (u *User) BeforeSave(tx *gorm.DB) (err error) {
//	//  email ，
//	if u.Email == "" {
//		u.Email = fmt.Sprintf("%s@example.com", u.Username)
//	}
//	return nil
//}

type UserList struct {
	Users []*User `json:"list,omitempty"`
	Pagination
}

// selfServiceRouteNames is the console surface every authenticated account
// has. The lists below are the UI projection of the same permission matrix
// that the API route middleware enforces: they decide which menu entries the
// panel renders, never whether the API accepts a request.
var selfServiceRouteNames = []string{
	"MyTagList", "MyAddressBookList", "MyInfo", "MyAddressBookCollection", "MyPeer", "MyShareRecordList", "MyLoginLog",
}

var operatorRouteNames = []string{
	"DashboardHome", "Peer", "DeviceGroup", "UserAddressBookName", "UserAddressBook", "UserTag", "DeviceToken", "ServerMetrics", "LoginLog",
}

var auditorRouteNames = []string{
	"DashboardHome", "LoginLog", "AuditConn", "AuditFile", "ShareRecord", "ServerMetrics",
}

var orgPortalRouteNames = []string{
	"OrgHome", "OrgUsers", "OrgUserAdd", "OrgUserEdit",
	"OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups",
}

// RouteNamesForRole returns the admin-console routes a role may open. An
// unknown or empty role falls back to the self-service surface (fail closed),
// and every call returns an independent slice the caller may mutate.
func RouteNamesForRole(role Role) []string {
	switch role {
	case RoleAdmin:
		return []string{"*"}
	case RoleOperator:
		return append(append([]string{}, selfServiceRouteNames...), operatorRouteNames...)
	case RoleAuditor:
		return append(append([]string{}, selfServiceRouteNames...), auditorRouteNames...)
	default:
		return append([]string{}, selfServiceRouteNames...)
	}
}

// RouteNamesForPrincipal returns the admin-console route projection for a
// principal. With organizations disabled it matches RouteNamesForRole. With
// organizations enabled, a self-service organization principal gains the
// organization portal routes allowed by its persisted role's permissions;
// global staff and other principals keep their existing projections. Every
// call returns an independent slice.
func RouteNamesForPrincipal(role Role, orgRole string, organizationsEnabled bool) []string {
	if !organizationsEnabled {
		return RouteNamesForRole(role)
	}
	switch role {
	case RoleAdmin:
		return []string{"*"}
	case RoleOperator, RoleAuditor:
		return RouteNamesForRole(role)
	case RoleSelfService:
		routes := append([]string{}, selfServiceRouteNames...)
		for _, name := range orgPortalRouteNames {
			if permission, ok := orgRoutePermissions[name]; ok && HasOrgPermission(orgRole, permission) {
				routes = append(routes, name)
			}
		}
		return routes
	default:
		return append([]string{}, selfServiceRouteNames...)
	}
}
