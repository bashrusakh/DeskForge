package model

// Organization is the root of organization ownership. Status 1 is enabled and
// 0 is disabled; SeatLimit 0 means no organization-specific seat ceiling.
// The name is not unique.
type Organization struct {
	IdModel
	Name      string `json:"name" gorm:"size:128;default:'';not null"`
	Status    int    `json:"status" gorm:"default:1;not null;index:idx_organizations_status"`
	SeatLimit int    `json:"seat_limit" gorm:"default:0;not null"`
	TimeModel
}

func (Organization) TableName() string { return "organizations" }

type OrganizationList struct {
	Organizations []*Organization `json:"list"`
	Pagination
}

const (
	OrganizationStatusDisabled = 0
	OrganizationStatusEnabled  = 1
)

// OrgRole values stored on users.org_role. Empty is reserved for global staff
// (role admin/operator/auditor), who are excluded from organization lists and
// attribution. v1 stores one organization per account; a future multi-org
// membership table can replace this column without changing the org root or
// the derived ownership of organization resources.
const (
	OrgRoleAdmin    = "org_admin"
	OrgRoleOperator = "org_operator"
	OrgRoleAuditor  = "org_auditor"
	OrgRoleMember   = "org_member"
)

// orgRoleOrder is the canonical order of valid organization roles: highest
// portal privilege first. Lists derived from it return fresh slices.
var orgRoleOrder = []string{
	OrgRoleAdmin,
	OrgRoleOperator,
	OrgRoleAuditor,
	OrgRoleMember,
}

// OrgRoles returns every valid organization role in canonical order. The
// returned slice is independent and may be mutated by the caller.
func OrgRoles() []string {
	return append([]string{}, orgRoleOrder...)
}

// ValidOrganizationRole reports whether role is a known organization role.
func ValidOrganizationRole(role string) bool {
	switch role {
	case OrgRoleAdmin, OrgRoleOperator, OrgRoleAuditor, OrgRoleMember:
		return true
	default:
		return false
	}
}

// OrgRoleOccupiesSeat reports whether an enabled self-service account with
// role occupies an organization seat. Every valid organization role occupies a
// seat; unknown and empty roles never do.
func OrgRoleOccupiesSeat(role string) bool {
	return ValidOrganizationRole(role)
}

// OrgSeatRoles returns the valid organization roles that occupy an
// organization seat in canonical order. It is kept separate from OrgRoles so
// seat policy can change independently of membership/list filters.
func OrgSeatRoles() []string {
	roles := make([]string, 0, len(orgRoleOrder))
	for _, role := range orgRoleOrder {
		if OrgRoleOccupiesSeat(role) {
			roles = append(roles, role)
		}
	}
	return roles
}
