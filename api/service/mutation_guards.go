package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

var (
	// ErrMutationGuardUnavailable reports that the singleton global guard row
	// or its table is missing, or that the row could not be locked. Callers
	// must fail closed.
	ErrMutationGuardUnavailable = errors.New("mutation guard unavailable")
	// errMutationGuardRetry signals that commercial enforcement appeared
	// between the pre-transaction guard decision and the locked transaction:
	// the transaction rolls back and retries with the global guard.
	errMutationGuardRetry = errors.New("mutation guard state changed")
)

// LockMutationGuardGlobal locks the singleton global mutation-guard row FOR
// UPDATE. A missing table or row fails closed with ErrMutationGuardUnavailable.
func LockMutationGuardGlobal(tx *gorm.DB) error {
	if tx == nil {
		return fmt.Errorf("%w: database is nil", ErrMutationGuardUnavailable)
	}
	var guard model.MutationGuard
	err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Where("name = ?", model.MutationGuardGlobal).
		First(&guard).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("%w: global row is missing", ErrMutationGuardUnavailable)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrMutationGuardUnavailable, err)
	}
	return nil
}

// LockOrganizationForUpdate locks one organization row FOR UPDATE and returns
// the persisted row. A missing organization returns gorm.ErrRecordNotFound;
// callers that require an enabled organization verify Status under the lock.
func LockOrganizationForUpdate(tx *gorm.DB, orgID uint) (*model.Organization, error) {
	if tx == nil {
		return nil, errors.New("organization lock: database is nil")
	}
	if orgID == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var org model.Organization
	if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		First(&org, orgID).Error; err != nil {
		return nil, err
	}
	return &org, nil
}

// LockOrganizationForShare locks one organization row FOR SHARE and re-checks
// from the locked row that it is enabled. A missing organization fails closed
// with ErrOrgContextDenied; a disabled one returns ErrOrganizationDisabled.
func LockOrganizationForShare(tx *gorm.DB, orgID uint) (*model.Organization, error) {
	if tx == nil {
		return nil, errors.New("organization lock: database is nil")
	}
	if orgID == 0 {
		return nil, ErrOrgContextDenied
	}
	var org model.Organization
	err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthShare}).
		First(&org, orgID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrOrgContextDenied
	}
	if err != nil {
		return nil, err
	}
	if org.Status != model.OrganizationStatusEnabled {
		return nil, ErrOrganizationDisabled
	}
	return &org, nil
}

// evaluateMutationEntitlementsTx evaluates effective entitlements inside tx
// and enforces the expired-license mutation gate before any write. When the
// operation checks an enforced global license quota, the caller must already
// hold the global mutation guard; otherwise it returns errMutationGuardRetry
// so the transaction can roll back and retry with the guard.
func evaluateMutationEntitlementsTx(tx *gorm.DB, checksGlobalQuota, globalGuardHeld bool) (Entitlements, error) {
	ent, err := effectiveEntitlementsForTx(tx)
	if err != nil {
		return Entitlements{}, err
	}
	if checksGlobalQuota && ent.Enforced && !globalGuardHeld {
		return Entitlements{}, errMutationGuardRetry
	}
	if err := ent.OrgMutationError(); err != nil {
		return Entitlements{}, err
	}
	return ent, nil
}

// withGlobalQuotaMutation runs fn in one transaction under the global mutation
// guard when commercial enforcement is active. Effective entitlements are
// evaluated inside the transaction after the guard and before fn, so the
// expired-license gate and quota counts share the guarded snapshot.
func withGlobalQuotaMutation(db *gorm.DB, fn func(tx *gorm.DB, ent Entitlements) error) error {
	return withGlobalQuotaMutationWithGlobalGuard(db, false, fn)
}

// withGlobalQuotaMutationWithGlobalGuard also takes the global guard when
// forceGlobalGuard is set, for unenforced writers that share another global
// invariant. The guard is acquired before entitlement evaluation so any
// consistent-read snapshot is created after the shared lock is held.
func withGlobalQuotaMutationWithGlobalGuard(db *gorm.DB, forceGlobalGuard bool, fn func(tx *gorm.DB, ent Entitlements) error) error {
	if db == nil {
		return errors.New("quota mutation: database is nil")
	}
	for attempt := 0; attempt < 2; attempt++ {
		pre, err := effectiveEntitlementsForTx(db)
		if err != nil {
			return err
		}
		needsGuard := pre.Enforced || forceGlobalGuard
		err = db.Transaction(func(tx *gorm.DB) error {
			if needsGuard {
				if err := LockMutationGuardGlobal(tx); err != nil {
					return err
				}
			}
			ent, err := evaluateMutationEntitlementsTx(tx, true, needsGuard)
			if err != nil {
				return err
			}
			return fn(tx, ent)
		})
		if errors.Is(err, errMutationGuardRetry) {
			continue
		}
		return err
	}
	return errMutationGuardRetry
}
