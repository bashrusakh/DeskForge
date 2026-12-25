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
	OrgRoleAdmin  = "org_admin"
	OrgRoleMember = "org_member"
)
