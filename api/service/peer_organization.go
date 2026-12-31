package service

import (
	"errors"
	"sort"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// isCanonicalPeerUuidHex reports whether value is a canonical lower-case hex
// UUID representation (non-empty, even length, lower hex only).
func isCanonicalPeerUuidHex(value string) bool {
	return value != "" && len(value)%2 == 0 && isLowerHex(value)
}

// isCanonicalPeerPkHex reports whether value is one Ed25519 public key in the
// canonical lower-case hex form stored by device_deployments.
func isCanonicalPeerPkHex(value string) bool {
	return len(value) == peerPkHexChars && isLowerHex(value)
}

// enabledReservationOrganization returns orgID when the organization exists and
// is enabled, otherwise 0. A missing organization is treated as unassigned,
// never as an error.
func enabledReservationOrganization(db *gorm.DB, orgID uint) (uint, error) {
	if db == nil || orgID == 0 {
		return 0, nil
	}
	var org model.Organization
	err := db.Select("id", "status").First(&org, orgID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if org.Status != model.OrganizationStatusEnabled {
		return 0, nil
	}
	return org.Id, nil
}

// consumedPeerDeploymentOrganization resolves a consumed deployment reservation
// for an exact peer identity tuple: id + canonical lower uuid_hex + canonical
// lower pk_hex, consumed_at > 0, with a positive enabled organization. It
// returns 0 when no such reservation exists or its organization is missing or
// disabled. The id is read first and compared byte-for-byte in Go so a
// case-insensitive database collation can never widen the match.
func consumedPeerDeploymentOrganization(db *gorm.DB, id, uuidHex, pkHex string) (uint, error) {
	if db == nil || id == "" || !isCanonicalPeerUuidHex(uuidHex) || !isCanonicalPeerPkHex(pkHex) {
		return 0, nil
	}
	var deployment model.DeviceDeployment
	err := db.Select("id", "uuid_hex", "pk_hex", "organization_id", "consumed_at").
		Where("id = ?", id).Limit(1).Find(&deployment).Error
	if err != nil {
		return 0, err
	}
	if deployment.Id != id || deployment.ConsumedAt <= 0 || deployment.OrganizationId == 0 ||
		deployment.UuidHex != uuidHex || deployment.PkHex != pkHex {
		return 0, nil
	}
	return enabledReservationOrganization(db, deployment.OrganizationId)
}

// peerOwnerBelongsToOrganization reports whether userID is absent (0) or names
// a non-global account whose organization equals orgID (>0).
func peerOwnerBelongsToOrganization(db *gorm.DB, userID, orgID uint) (bool, error) {
	if userID == 0 {
		return true, nil
	}
	if orgID == 0 {
		return false, nil
	}
	var user model.User
	err := db.Select("id", "role", "organization_id").First(&user, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if isGlobalStaffRole(effectiveUserRole(&user)) {
		return false, nil
	}
	return user.OrganizationId == orgID, nil
}

// peerGroupBelongsToOrganization reports whether groupID is absent (0) or names
// a device group whose organization equals orgID (>0).
func peerGroupBelongsToOrganization(db *gorm.DB, groupID, orgID uint) (bool, error) {
	if groupID == 0 {
		return true, nil
	}
	if orgID == 0 {
		return false, nil
	}
	var group model.DeviceGroup
	err := db.Select("id", "organization_id").First(&group, groupID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return group.OrganizationId == orgID, nil
}

// peerOwnershipBelongsToOrganization reports whether every existing owner or
// device group of a peer belongs to orgID (absent values are allowed).
func peerOwnershipBelongsToOrganization(db *gorm.DB, userId, groupId, orgID uint) (bool, error) {
	ok, err := peerOwnerBelongsToOrganization(db, userId, orgID)
	if err != nil || !ok {
		return ok, err
	}
	return peerGroupBelongsToOrganization(db, groupId, orgID)
}

// applyPeerOrganizationClaimTx claims an org=0 peer row for orgID inside the
// caller's transaction. The caller must already hold the organization SHARE
// lock and the peer row FOR UPDATE lock. Existing owner/group rows must be
// absent or belong to orgID so downgrade state cannot be reattributed. The
// update is conditional on organization_id = 0; a row that changed meanwhile
// is refused as a conflict.
func applyPeerOrganizationClaimTx(tx *gorm.DB, row *model.Peer, orgID uint) error {
	if row == nil || orgID == 0 {
		return ErrPeerOrganizationMismatch
	}
	if row.OrganizationId != 0 {
		return ErrPeerOrganizationMismatch
	}
	ok, err := peerOwnershipBelongsToOrganization(tx, row.UserId, row.GroupId, orgID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrPeerOrganizationMismatch
	}
	res := tx.Model(&model.Peer{}).
		Where("row_id = ? AND organization_id = 0", row.RowId).
		UpdateColumn("organization_id", orgID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrPeerOrganizationMismatch
	}
	row.OrganizationId = orgID
	return nil
}

// errPeerOrganizationClaimSkipped marks a claim that cannot attribute the
// pending organization because it is disabled or disappeared under the lock.
// The peer row stays unassigned (organization_id = 0).
var errPeerOrganizationClaimSkipped = errors.New("peer organization claim skipped")

// claimPeerOrganizationByRowID claims one existing org=0 peer row for orgID.
// It takes the organization SHARE lock first and then the peer row FOR UPDATE
// lock, refuses conflicting ownership, and conditionally updates
// organization_id = 0 -> orgID. A disabled or missing organization leaves the
// row unclaimed (claimed=false, err=nil); conflicting ownership or a concurrent
// claim returns an error.
func claimPeerOrganizationByRowID(db *gorm.DB, rowID, orgID uint) (model.Peer, bool, error) {
	if db == nil || rowID == 0 || orgID == 0 {
		return model.Peer{}, false, nil
	}
	var updated model.Peer
	claimed := false
	err := db.Transaction(func(tx *gorm.DB) error {
		org, err := LockOrganizationForShare(tx, orgID)
		if err != nil {
			if errors.Is(err, ErrOrganizationDisabled) || errors.Is(err, ErrOrgContextDenied) || errors.Is(err, gorm.ErrRecordNotFound) {
				return errPeerOrganizationClaimSkipped
			}
			return err
		}
		if org.Status != model.OrganizationStatusEnabled {
			return errPeerOrganizationClaimSkipped
		}
		var current model.Peer
		err = tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where("row_id = ?", rowID).First(&current).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrPeerOrganizationMismatch
		}
		if err != nil {
			return err
		}
		if err := applyPeerOrganizationClaimTx(tx, &current, orgID); err != nil {
			return err
		}
		updated = current
		claimed = true
		return nil
	})
	if errors.Is(err, errPeerOrganizationClaimSkipped) {
		return model.Peer{}, false, nil
	}
	if err != nil {
		return model.Peer{}, false, err
	}
	return updated, claimed, nil
}

// lockPeerAttributionOrganizationsTx takes the organization SHARE lock for each
// distinct positive organization id on rows, in ascending id order so
// concurrent batches cannot deadlock. Rows whose organization is missing or
// disabled under the lock are reset to organization_id = 0, keeping the
// attribution fail-closed against a concurrent disable.
func lockPeerAttributionOrganizationsTx(tx *gorm.DB, rows []*model.Peer) error {
	orgSet := map[uint]struct{}{}
	for _, row := range rows {
		if row != nil && row.OrganizationId > 0 {
			orgSet[row.OrganizationId] = struct{}{}
		}
	}
	if len(orgSet) == 0 {
		return nil
	}
	orgIDs := make([]uint, 0, len(orgSet))
	for orgID := range orgSet {
		orgIDs = append(orgIDs, orgID)
	}
	sort.Slice(orgIDs, func(i, j int) bool { return orgIDs[i] < orgIDs[j] })
	disabled := map[uint]bool{}
	for _, orgID := range orgIDs {
		_, err := LockOrganizationForShare(tx, orgID)
		switch {
		case errors.Is(err, ErrOrganizationDisabled), errors.Is(err, ErrOrgContextDenied), errors.Is(err, gorm.ErrRecordNotFound):
			disabled[orgID] = true
		case err != nil:
			return err
		}
	}
	if len(disabled) > 0 {
		for _, row := range rows {
			if row != nil && disabled[row.OrganizationId] {
				row.OrganizationId = 0
			}
		}
	}
	return nil
}
