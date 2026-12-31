package model

// MutationGuardGlobal is the singleton guard row used to serialize operations
// that change global license quotas or global administrator invariants.
const MutationGuardGlobal = "global"

// MutationGuard names one logical mutation serialization row. Locking the
// named row with SELECT ... FOR UPDATE is the global lock; an absent table or
// row is a fail-closed error for callers. Migration seeds the "global" row.
type MutationGuard struct {
	Name string `json:"-" gorm:"type:varchar(32);primaryKey"`
}

// TableName returns the fixed table name so the GORM pluralizer cannot drift.
func (MutationGuard) TableName() string { return "mutation_guards" }
