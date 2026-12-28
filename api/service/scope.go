package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
)

// Scope is the organization boundary of a service operation. A zero value is
// invalid: an organization scope always carries OrgId > 0 and the global scope
// never carries an organization id. Scope must come from the persisted
// principal or an explicitly authorized global operation, never from a
// request field.
type Scope struct {
	Global bool
	OrgId  uint
}

const (
	ScopeKindGlobal = "global"
	ScopeKindOrg    = "org"
	// ScopeKindNone classifies an authenticated non-user credential (such as
	// a device API token) that has no user or organization principal scope.
	ScopeKindNone    = "none"
	ScopeKindInvalid = "invalid"
)

var (
	// ErrOrgScopeRequired reports a missing organization scope; it is never
	// treated as a match-all filter.
	ErrOrgScopeRequired = errors.New("organization scope is required")
	// ErrScopeInvalid reports a malformed scope such as Global with OrgId set.
	ErrScopeInvalid = errors.New("invalid organization scope")
)

// GlobalScope returns the explicit global scope.
func GlobalScope() Scope {
	return Scope{Global: true}
}

// OrgScope builds a scope for a concrete organization id.
func OrgScope(orgId uint) (Scope, error) {
	if orgId == 0 {
		return Scope{}, ErrOrgScopeRequired
	}
	return Scope{OrgId: orgId}, nil
}

// Validate rejects a zero or mixed scope.
func (s Scope) Validate() error {
	if s.Global && s.OrgId != 0 {
		return fmt.Errorf("%w: global scope must not carry an organization id", ErrScopeInvalid)
	}
	if !s.Global && s.OrgId == 0 {
		return ErrOrgScopeRequired
	}
	return nil
}

// Valid reports whether s is a well-formed scope.
func (s Scope) Valid() bool {
	return s.Validate() == nil
}

// RequireOrg rejects global and invalid scopes for org-only operations.
func (s Scope) RequireOrg() error {
	if err := s.Validate(); err != nil {
		return err
	}
	if s.Global {
		return ErrOrgScopeRequired
	}
	return nil
}

// Kind returns the bounded log classification of the scope.
func (s Scope) Kind() string {
	if err := s.Validate(); err != nil {
		return ScopeKindInvalid
	}
	if s.Global {
		return ScopeKindGlobal
	}
	return ScopeKindOrg
}

// ScopeQuery applies the organization predicate to db. A global scope is an
// explicit no-op; an invalid or zero scope returns an error before any query
// runs, so it can never become a match-all filter.
func ScopeQuery(db *gorm.DB, scope Scope) (*gorm.DB, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: database is nil", ErrScopeInvalid)
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return db, nil
	}
	return db.Where("organization_id = ?", scope.OrgId), nil
}

// FirstInScope loads one row matching query inside scope. A foreign or absent
// row returns gorm.ErrRecordNotFound, indistinguishable to the caller.
func FirstInScope(db *gorm.DB, scope Scope, dest any, query string, args ...any) error {
	if dest == nil {
		return fmt.Errorf("%w: destination is nil", ErrScopeInvalid)
	}
	tx, err := ScopeQuery(db, scope)
	if err != nil {
		return err
	}
	if query != "" {
		tx = tx.Where(query, args...)
	}
	return tx.First(dest).Error
}

// AllInScope loads every row matching query inside scope. An invalid scope is
// an error before the query executes.
func AllInScope(db *gorm.DB, scope Scope, dest any, query string, args ...any) error {
	if dest == nil {
		return fmt.Errorf("%w: destination is nil", ErrScopeInvalid)
	}
	tx, err := ScopeQuery(db, scope)
	if err != nil {
		return err
	}
	if query != "" {
		tx = tx.Where(query, args...)
	}
	return tx.Find(dest).Error
}

// uniqueIDs returns the distinct ids in first-occurrence order.
func uniqueIDs(ids []uint) []uint {
	unique := make([]uint, 0, len(ids))
	seen := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return unique
}

// AllByIDsInScope loads all rows for ids inside scope and rejects the whole
// batch with gorm.ErrRecordNotFound when any distinct id is foreign or absent.
// T must be a non-pointer model type with an id primary key; the slice is
// empty for an empty id list.
func AllByIDsInScope[T any](db *gorm.DB, scope Scope, ids []uint) ([]T, error) {
	tx, err := ScopeQuery(db, scope)
	if err != nil {
		return nil, err
	}
	rows := make([]T, 0, len(ids))
	unique := uniqueIDs(ids)
	if len(unique) == 0 {
		return rows, nil
	}
	if err := tx.Model(new(T)).Where("id IN ?", unique).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) != len(unique) {
		return nil, gorm.ErrRecordNotFound
	}
	return rows, nil
}

// deleteModelInScope deletes one row inside an enabled scope. The scope
// predicate is part of the DELETE so a row that leaves scope concurrently is
// not removed; a foreign, absent or escaped id returns gorm.ErrRecordNotFound
// without deleting anything.
func deleteModelInScope(db *gorm.DB, scope Scope, row any, id uint) error {
	if _, err := RequireEnabledOrganizationForScope(db, scope); err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := FirstInScope(tx, scope, row, "id = ?", id); err != nil {
			return err
		}
		query, err := ScopeQuery(tx.Model(row), scope)
		if err != nil {
			return err
		}
		res := query.Where("id = ?", id).Delete(row)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// batchDeleteModelsInScope deletes a batch inside an enabled scope. The scope
// predicate is part of the DELETE and every distinct requested row must be
// deleted or the whole transaction rolls back with gorm.ErrRecordNotFound.
func batchDeleteModelsInScope[T any](db *gorm.DB, scope Scope, ids []uint) error {
	if _, err := RequireEnabledOrganizationForScope(db, scope); err != nil {
		return err
	}
	unique := uniqueIDs(ids)
	if len(unique) == 0 {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if _, err := AllByIDsInScope[T](tx, scope, unique); err != nil {
			return err
		}
		var modelValue T
		query, err := ScopeQuery(tx.Model(&modelValue), scope)
		if err != nil {
			return err
		}
		res := query.Where("id IN ?", unique).Delete(&modelValue)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != int64(len(unique)) {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}
