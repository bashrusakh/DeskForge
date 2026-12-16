package model

// DataMigration records completion of a named one-time data migration. The
// completion row is written in the same transaction as the migrated data, so
// its presence proves the data changes committed.
type DataMigration struct {
	Name string `gorm:"primaryKey;size:100" json:"name"`
	TimeModel
}
