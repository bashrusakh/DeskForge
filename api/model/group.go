package model

const (
	GroupTypeDefault = 1 //
	GroupTypeShare   = 2 //
)

type Group struct {
	IdModel
	OrganizationId uint   `json:"organization_id" gorm:"column:organization_id;default:0;not null;index:idx_groups_org"`
	Name           string `json:"name" gorm:"default:'';not null;"`
	Type           int    `json:"type" gorm:"default:1;not null;"`
	TimeModel
}

type GroupList struct {
	Groups []*Group `json:"list"`
	Pagination
}

type DeviceGroup struct {
	IdModel
	OrganizationId uint   `json:"organization_id" gorm:"column:organization_id;default:0;not null;index:idx_device_groups_org"`
	Name           string `json:"name" gorm:"default:'';not null;"`
	TimeModel
}

type DeviceGroupList struct {
	DeviceGroups []*DeviceGroup `json:"list"`
	Pagination
}
