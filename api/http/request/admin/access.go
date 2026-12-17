package admin

// AccessPolicyForm updates the unassigned-device mode of the singleton policy.
// There is deliberately no switch_bypass field: it stays read-only.
type AccessPolicyForm struct {
	Unassigned string `json:"unassigned" validate:"required,oneof=any logged_in admin_only"`
}

// UserGroupRuleForm creates one directional group rule. Equal ids are allowed
// and mean the intra-group rule.
type UserGroupRuleForm struct {
	FromGroupId uint `json:"from_group_id" validate:"required"`
	ToGroupId   uint `json:"to_group_id" validate:"required"`
}

// UserGroupRuleQuery filters the rule list by either direction endpoint.
type UserGroupRuleQuery struct {
	PageQuery
	FromGroupId uint `form:"from_group_id"`
	ToGroupId   uint `form:"to_group_id"`
}

// DeviceGroupGrantForm creates one grant for a device group.
type DeviceGroupGrantForm struct {
	DeviceGroupId uint   `json:"device_group_id" validate:"required"`
	GranteeType   string `json:"grantee_type" validate:"required,oneof=user group"`
	GranteeId     uint   `json:"grantee_id" validate:"required"`
}

// DeviceGroupGrantQuery filters the grant list.
type DeviceGroupGrantQuery struct {
	PageQuery
	DeviceGroupId uint   `form:"device_group_id"`
	GranteeType   string `form:"grantee_type"`
	GranteeId     uint   `form:"grantee_id"`
}

// AccessIdForm names one access row for deletion.
type AccessIdForm struct {
	Id uint `json:"id" validate:"required"`
}

// AccessReportQuery pages the bounded unverified-assignment list of the
// pre-activation report.
type AccessReportQuery struct {
	PageQuery
}
