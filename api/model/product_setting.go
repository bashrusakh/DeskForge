package model

// ProductSetting contains an explicit operator override only. The deployment
// configuration is never imported. Name is the stable catalog identifier;
// Value contains a validated JSON scalar or encrypted JSON for a write-only secret.
type ProductSetting struct {
	Name  string `gorm:"primaryKey;size:100" json:"name"`
	Value string `gorm:"type:text;not null" json:"-"`
	TimeModel
}
