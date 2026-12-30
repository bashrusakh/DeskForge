package service

import (
	"errors"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

var (
	// ErrPeerOrganizationMismatch rejects an address-book/share peer whose
	// persisted organization differs from the owner account's organization.
	ErrPeerOrganizationMismatch = errors.New("peer organization mismatch")
	// ErrRuleOrganizationInvalid rejects a collection sharing rule whose
	// collection owner or grantee is outside the owner's organization (>0).
	ErrRuleOrganizationInvalid = errors.New("collection rule must reference objects in the same organization")
	// ErrRuleGranteeGlobalStaff rejects a sharing rule targeting global staff.
	ErrRuleGranteeGlobalStaff = errors.New("share grantee must not be a global staff account")
	// ErrShareOrganizationMismatch rejects a web-client share whose owner,
	// address-book row and peer do not belong to the same organization.
	ErrShareOrganizationMismatch = errors.New("share owner and peer must belong to the same organization")
)

// personalScopeQuery applies the owner-organization predicate to a personal
// table that has no organization_id column. The owner is resolved through the
// indexed users.organization_id subquery (no N+1 and no LIKE matching). Global
// scope is the explicit legacy no-op; an invalid scope fails before any query
// runs.
func personalScopeQuery(db *gorm.DB, scope Scope, ownerColumn string) (*gorm.DB, error) {
	if db == nil {
		return nil, errors.New("personal scope: database is nil")
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return db, nil
	}
	if ownerColumn == "" {
		ownerColumn = "user_id"
	}
	return db.Where(ownerColumn+" IN (SELECT id FROM users WHERE organization_id = ? AND role = ?)",
		scope.OrgId, model.RoleSelfService), nil
}

// excludeForeignPeerEntries filters an address-book query so entries whose
// device id exists in a foreign or unassigned peer row are not returned to an
// organization principal. Entries with no peer row remain visible.
func excludeForeignPeerEntries(tx *gorm.DB, scope Scope) *gorm.DB {
	if scope.Global || tx == nil {
		return tx
	}
	return tx.Where("id NOT IN (SELECT id FROM peers WHERE organization_id <> ?)", scope.OrgId)
}

// excludeForeignSharePeerRecords filters share-record queries so a record
// whose peer id exists only in a foreign or unassigned organization is inert
// for an organization principal. Records without a peer row remain visible.
func excludeForeignSharePeerRecords(tx *gorm.DB, scope Scope) *gorm.DB {
	if scope.Global || tx == nil {
		return tx
	}
	return tx.Where("peer_id NOT IN (SELECT id FROM peers WHERE organization_id <> ?)", scope.OrgId)
}

// loadUserInScope loads one persisted user inside scope. Foreign and absent
// rows return the same gorm.ErrRecordNotFound.
func loadUserInScope(db *gorm.DB, scope Scope, id uint) (*model.User, error) {
	if db == nil || id == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var user model.User
	if err := FirstInScope(db, scope, &user, "id = ?", id); err != nil {
		return nil, err
	}
	return &user, nil
}

// ownerValidationScope resolves a validation scope from a persisted owner user
// without trusting request fields. An org-owned owner yields its org scope;
// an org=0 owner yields the explicit global scope for legacy/global-staff rows.
func ownerValidationScope(db *gorm.DB, ownerUserID uint) (Scope, error) {
	if db == nil || ownerUserID == 0 {
		return Scope{}, gorm.ErrRecordNotFound
	}
	var owner model.User
	if err := db.Select("id", "organization_id").First(&owner, ownerUserID).Error; err != nil {
		return Scope{}, err
	}
	if owner.OrganizationId == 0 {
		return GlobalScope(), nil
	}
	return OrgScope(owner.OrganizationId)
}

// ValidatePeerOrganizationForOwner verifies flag-on that every existing peer
// row for peerID belongs to the same organization as ownerUserID. Missing
// owner rows fail; missing peer rows are allowed for address-book contacts that
// predate projection sync, while requireExisting rejects them for shares.
func ValidatePeerOrganizationForOwner(db *gorm.DB, scope Scope, ownerUserID uint, peerID string, requireExisting bool) error {
	if db == nil {
		return errors.New("peer organization validation: database is nil")
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if ownerUserID == 0 || peerID == "" {
		return gorm.ErrInvalidData
	}
	owner, err := loadUserInScope(db, scope, ownerUserID)
	if err != nil {
		return err
	}
	var organizations []uint
	if err := db.Model(&model.Peer{}).Where("id = ?", peerID).
		Pluck("organization_id", &organizations).Error; err != nil {
		return err
	}
	if requireExisting && len(organizations) == 0 {
		return ErrPeerOrganizationMismatch
	}
	for _, organizationID := range organizations {
		if organizationID != owner.OrganizationId {
			return ErrPeerOrganizationMismatch
		}
	}
	return nil
}

// validateCollectionRuleForShare enforces the flag-on sharing-rule invariant:
// the collection owner and the grantee (user or group) belong to the same
// organization > 0, and a user grantee is not global staff. The actor scope is
// enforced when it is an organization scope.
func validateCollectionRuleForShare(db *gorm.DB, scope Scope, rule *model.AddressBookCollectionRule) error {
	if db == nil || rule == nil {
		return gorm.ErrInvalidData
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if rule.UserId == 0 || rule.CollectionId == 0 || rule.ToId == 0 {
		return ErrRuleOrganizationInvalid
	}
	owner, err := loadUserInScope(db, scope, rule.UserId)
	if err != nil {
		return err
	}
	if owner.OrganizationId == 0 || isGlobalStaffRole(effectiveUserRole(owner)) {
		return ErrRuleOrganizationInvalid
	}
	var collection model.AddressBookCollection
	if err := db.First(&collection, rule.CollectionId).Error; err != nil {
		return err
	}
	if collection.UserId != rule.UserId {
		return ErrRuleOrganizationInvalid
	}
	switch rule.Type {
	case model.ShareAddressBookRuleTypePersonal:
		if rule.ToId == rule.UserId {
			return ErrRuleOrganizationInvalid
		}
		var grantee model.User
		if err := db.First(&grantee, rule.ToId).Error; err != nil {
			return err
		}
		if grantee.OrganizationId != owner.OrganizationId || grantee.OrganizationId == 0 {
			return ErrRuleOrganizationInvalid
		}
		if isGlobalStaffRole(effectiveUserRole(&grantee)) {
			return ErrRuleGranteeGlobalStaff
		}
	case model.ShareAddressBookRuleTypeGroup:
		var group model.Group
		if err := db.First(&group, rule.ToId).Error; err != nil {
			return err
		}
		if group.OrganizationId != owner.OrganizationId || group.OrganizationId == 0 {
			return ErrRuleOrganizationInvalid
		}
	default:
		return ErrRuleOrganizationInvalid
	}
	return nil
}

// derivedScopeForActor resolves the persisted scope of an actor passed to an
// unchanged service method while organizations are enabled. Failures deny.
func derivedScopeForActor(actor *model.User) (Scope, error) {
	if actor == nil || actor.Id == 0 || DB == nil {
		return Scope{}, ErrOrgContextDenied
	}
	principal, err := ResolvePrincipal(DB, actor.Id)
	if err != nil {
		return Scope{}, err
	}
	return principal.Scope, nil
}

// ValidateSharedPeerOrganization verifies flag-on that a web-client share's
// owner account is enabled, its organization (when positive) exists and is
// enabled, and the address-book row and peer belong to the same organization.
// It returns the owner organization id for scoped peer lookups.
func (s *AddressBookService) ValidateSharedPeerOrganization(sr *model.ShareRecord) (uint, error) {
	if DB == nil || sr == nil || sr.UserId == 0 || sr.PeerId == "" {
		return 0, gorm.ErrRecordNotFound
	}
	var owner model.User
	if err := DB.Select("id", "organization_id", "status").First(&owner, sr.UserId).Error; err != nil {
		return 0, err
	}
	if owner.Status != model.COMMON_STATUS_ENABLE {
		return 0, ErrShareOrganizationMismatch
	}
	if owner.OrganizationId > 0 {
		var org model.Organization
		if err := DB.Select("id", "status").First(&org, owner.OrganizationId).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return 0, ErrShareOrganizationMismatch
			}
			return 0, err
		}
		if org.Status != model.OrganizationStatusEnabled {
			return 0, ErrOrganizationDisabled
		}
	}
	var entry model.AddressBook
	if err := DB.Select("row_id", "user_id", "id").
		Where("user_id = ? AND id = ?", sr.UserId, sr.PeerId).First(&entry).Error; err != nil {
		return 0, err
	}
	var peerOrgs []uint
	if err := DB.Model(&model.Peer{}).Where("id = ?", sr.PeerId).
		Pluck("organization_id", &peerOrgs).Error; err != nil {
		return 0, err
	}
	if len(peerOrgs) == 0 {
		return 0, ErrShareOrganizationMismatch
	}
	for _, organizationID := range peerOrgs {
		if organizationID != owner.OrganizationId {
			return 0, ErrShareOrganizationMismatch
		}
	}
	return owner.OrganizationId, nil
}
