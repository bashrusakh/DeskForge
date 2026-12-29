package service

import (
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// Peer assignment error classes. Their texts never contain a device id, UUID
// or account value.
var (
	// ErrPeerAssignInvalid rejects a request without a device row.
	ErrPeerAssignInvalid = errors.New("peer assign: invalid request")
	// ErrPeerAssignUserNotFound rejects a requested owner that does not exist.
	ErrPeerAssignUserNotFound = errors.New("peer assign: user not found")
	// ErrPeerAssignGroupNotFound rejects a requested device group that does
	// not exist.
	ErrPeerAssignGroupNotFound = errors.New("peer assign: device group not found")
	// ErrPeerAssignOrgInvalid rejects a flag-on final assignment whose owner
	// and group organizations are inconsistent. It never carries identifiers.
	ErrPeerAssignOrgInvalid = errors.New("peer assign: organization assignment is invalid")
	// errPeerAssignUserLockRetry re-runs the transaction when the existing
	// owner changed between the pre-read used to choose the user lock and the
	// locked peer read.
	errPeerAssignUserLockRetry = errors.New("peer assign: owner changed during lock")
)

// assignDeviceAfterUserLockTestHook runs after AssignDevice has locked the
// final user row and before it locks the peer row. Tests use it to schedule a
// concurrent permanent deletion; production leaves it nil.
var assignDeviceAfterUserLockTestHook func()

// PeerAssignResult is the updated assignment projection of one device row.
// AssignmentState is the stored state after the request: an explicit non-zero
// owner verifies it, an explicit 0 unassigns it, and an omitted owner preserves
// the previous state.
type PeerAssignResult struct {
	RowId           uint `json:"row_id"`
	UserId          uint `json:"user_id"`
	GroupId         uint `json:"group_id"`
	AssignmentState int  `json:"assignment_state"`
}

// peerAssignRejected reports whether err is a request rejection decided before
// any row was written. Such a request has no mutation to audit.
func peerAssignRejected(err error) bool {
	return errors.Is(err, ErrPeerNotMatched) ||
		errors.Is(err, ErrPeerAssignUserNotFound) ||
		errors.Is(err, ErrPeerAssignGroupNotFound) ||
		errors.Is(err, ErrPeerAssignOrgInvalid) ||
		errors.Is(err, gorm.ErrRecordNotFound)
}

// AssignDevice sets or clears the administrative owner and device group of one
// matched device registration and writes one success audit entry.
//
// Exact rules:
//
//   - The row must be a matched HBBS registration (GUID present, match state
//     matched). Identity, presence, status projection and tokens are never
//     written: only user_id, group_id and assignment_state change.
//   - A nil user_id/group_id leaves that field unchanged; a pointer to 0
//     explicitly clears it. A non-zero user must exist and a non-zero group
//     must be an existing device group, checked inside the same transaction.
//   - assignment_state is authoritative stored state, never a function of
//     user_id: an omitted user_id preserves it exactly (a legacy unverified
//     owner is not promoted by a group-only or empty request), an explicit
//     non-zero user_id sets it verified even when it names the current owner,
//     and an explicit 0 sets it none. group_id never changes it.
//   - The row read, the update and the success audit entry share one
//     transaction, so a failed audit write changes nothing.
//   - A request that changes nothing is an idempotent success and writes no
//     audit entry: the original entry already records the operation.
//   - A transaction error alone does not prove the rollback: the post-state is
//     verified before a failure entry is classified.
//   - The assignment quotas (managed_devices, assignments) are checked under
//     the quota lock before the transaction, and the lock is held until it
//     ends, so two concurrent assignments cannot both pass a check that only
//     one fits. The check runs before the transaction because counting through
//     the global pool while the transaction holds a single-connection pool
//     would deadlock.
func (ps *PeerService) AssignDevice(rowId uint, userId, groupId *uint, operator *model.User) (*PeerAssignResult, error) {
	if rowId == 0 {
		return nil, ErrPeerAssignInvalid
	}
	var before model.Peer
	var result PeerAssignResult
	// writeAttempted separates a transaction that failed before the update
	// (nothing to roll back) from one that may have written the row.
	writeAttempted := false
	var outcome serverAuditTxResult
	var finalOrgID uint
	finalOrgKnown := false
	// The quota lock is held across the check and the transaction: no other
	// quota-consuming operation can interleave between them. The pre-read and
	// the check run before the transaction so counting through the global
	// pool cannot deadlock a single-connection pool.
	sectionErr := license().WithQuotaLock(func(check func(name string, additional uint64) error) error {
		var current model.Peer
		if err := DB.Select("row_id", "user_id", "group_id").
			Where("row_id = ?", rowId).First(&current).Error; err != nil {
			return err
		}
		targetUserId, targetGroupId := current.UserId, current.GroupId
		if userId != nil {
			targetUserId = *userId
		}
		if groupId != nil {
			targetGroupId = *groupId
		}
		for _, name := range PeerQuotaDeltaNames(&current, targetUserId, targetGroupId) {
			if err := check(name, 1); err != nil {
				return err
			}
		}
		for attempt := 0; attempt < 2; attempt++ {
			before = model.Peer{}
			result = PeerAssignResult{}
			writeAttempted = false
			finalOrgID = 0
			finalOrgKnown = false
			candidateUserID := uint(0)
			if userId != nil {
				if *userId > 0 {
					candidateUserID = *userId
				}
			} else if attempt == 0 {
				candidateUserID = current.UserId
			} else {
				var fresh model.Peer
				if err := DB.Select("row_id", "user_id").Where("row_id = ?", rowId).
					First(&fresh).Error; err != nil {
					return err
				}
				candidateUserID = fresh.UserId
			}
			pendingUserNotFound := false
			var lockedUser *model.User
			outcome = serverAuditTransaction(func(tx *gorm.DB) error {
				// Shared lock order: account row before peer row, so permanent
				// account deletion and assignment serialize on the same lock.
				if candidateUserID > 0 {
					var user model.User
					err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&user, candidateUserID).Error
					if errors.Is(err, gorm.ErrRecordNotFound) {
						pendingUserNotFound = true
					} else if err != nil {
						return err
					} else {
						lockedUser = &user
					}
				}
				if lockedUser != nil && assignDeviceAfterUserLockTestHook != nil {
					assignDeviceAfterUserLockTestHook()
				}
				var lockedGroup *model.DeviceGroup
				pendingGroupNotFound := false
				if groupId != nil && *groupId > 0 {
					var group model.DeviceGroup
					err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
						Select("id", "organization_id").First(&group, *groupId).Error
					if errors.Is(err, gorm.ErrRecordNotFound) {
						pendingGroupNotFound = true
					} else if err != nil {
						return err
					} else {
						lockedGroup = &group
					}
				}
				if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
					Where("row_id = ?", rowId).First(&before).Error; err != nil {
					return err
				}
				if before.Guid == nil || *before.Guid == "" || before.MatchState != model.PeerMatchStateMatched {
					return ErrPeerNotMatched
				}
				if userId == nil && before.UserId != candidateUserID {
					return errPeerAssignUserLockRetry
				}
				if pendingUserNotFound {
					return ErrPeerAssignUserNotFound
				}
				targetUserId, targetGroupId := before.UserId, before.GroupId
				if userId != nil {
					targetUserId = *userId
				}
				if groupId != nil {
					targetGroupId = *groupId
				}
				if targetUserId > 0 && (lockedUser == nil || lockedUser.Id != targetUserId) {
					return errPeerAssignUserLockRetry
				}
				if targetGroupId > 0 {
					if groupId != nil && *groupId > 0 {
						if pendingGroupNotFound || lockedGroup == nil || lockedGroup.Id != targetGroupId {
							return ErrPeerAssignGroupNotFound
						}
					} else {
						var count int64
						if err := tx.Model(&model.DeviceGroup{}).Where("id = ?", targetGroupId).Count(&count).Error; err != nil {
							return err
						}
						if count == 0 {
							return ErrPeerAssignGroupNotFound
						}
					}
				}
				// An omitted user_id preserves the stored assignment state exactly:
				// deriving it from the resulting owner would silently promote a legacy
				// unverified assignment. Only naming an owner (non-zero) verifies it,
				// and an explicit 0 unassigns it.
				targetAssignment := before.AssignmentState
				if userId != nil {
					if targetUserId > 0 {
						targetAssignment = model.PeerAssignmentStateVerified
					} else {
						targetAssignment = model.PeerAssignmentStateNone
					}
				}
				result = PeerAssignResult{
					RowId:           before.RowId,
					UserId:          targetUserId,
					GroupId:         targetGroupId,
					AssignmentState: targetAssignment,
				}
				if targetUserId == before.UserId && targetGroupId == before.GroupId &&
					targetAssignment == before.AssignmentState {
					return nil
				}
				if organizationsFeatureEnabled() {
					groupOrg := uint(0)
					if targetGroupId > 0 {
						var group model.DeviceGroup
						if lockedGroup != nil && lockedGroup.Id == targetGroupId {
							group = *lockedGroup
						} else if err := tx.Select("id", "organization_id").First(&group, targetGroupId).Error; err != nil {
							return err
						}
						groupOrg = group.OrganizationId
					}
					ownerOrg := uint(0)
					if targetUserId > 0 && targetAssignment == model.PeerAssignmentStateVerified {
						if !isGlobalStaffRole(effectiveUserRole(lockedUser)) &&
							lockedUser.OrganizationId > 0 {
							if !validOrganizationRole(lockedUser.OrgRole) {
								return ErrPeerAssignOrgInvalid
							}
							orgID, err := orgMembershipOrgID(tx, lockedUser)
							if err != nil {
								return err
							}
							if orgID == 0 {
								return ErrPeerAssignOrgInvalid
							}
							ownerOrg = orgID
						}
						if groupOrg > 0 && (ownerOrg == 0 || ownerOrg != groupOrg) {
							return ErrPeerAssignOrgInvalid
						}
					}
					if targetUserId > 0 && targetAssignment == model.PeerAssignmentStateVerified && ownerOrg > 0 {
						finalOrgID = ownerOrg
					} else {
						finalOrgID = groupOrg
					}
					finalOrgKnown = true
				}
				writeAttempted = true
				res := tx.Model(&model.Peer{}).Where("row_id = ?", before.RowId).UpdateColumns(map[string]any{
					"user_id":          targetUserId,
					"group_id":         targetGroupId,
					"assignment_state": targetAssignment,
				})
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					return gorm.ErrRecordNotFound
				}
				entry, err := peerAuditEntryWithDB(tx, operator, model.ServerAuditActionPeerAssign, &before)
				if err != nil {
					return err
				}
				if organizationsFeatureEnabled() && finalOrgKnown {
					entry.OrganizationId = featureAuditOrganization(finalOrgID)
				}
				if targetUserId != before.UserId {
					entry.Context.Ids("user_id", before.UserId, targetUserId)
				}
				if targetGroupId != before.GroupId {
					entry.Context.Ids("group_id", before.GroupId, targetGroupId)
				}
				if targetAssignment != before.AssignmentState {
					entry.Context.Ids("assignment_state", uint(before.AssignmentState), uint(targetAssignment))
				}
				return recordServerAudit(tx, entry)
			})
			if errors.Is(outcome.closureErr, errPeerAssignUserLockRetry) && attempt == 0 {
				continue
			}
			if outcome.txErr != nil {
				if outcome.closureErr != nil && peerAssignRejected(outcome.closureErr) {
					return outcome.closureErr
				}
				return outcome.txErr
			}
			return nil
		}
		return nil
	})
	if sectionErr == nil && outcome.txErr == nil {
		return &result, nil
	}
	if sectionErr != nil && (peerAssignRejected(sectionErr) || IsEntitlementError(sectionErr)) {
		return nil, sectionErr
	}
	if !outcome.closureRan {
		// The pre-read or the quota check failed before any transaction ran.
		return nil, sectionErr
	}
	// A transaction error alone does not prove the rollback: verify that every
	// written column still carries its previous value. A transaction that
	// failed before the update attempted no write, so its rollback is trivial.
	var after model.Peer
	readErr := DB.Select("row_id", "user_id", "group_id", "assignment_state").
		Where("row_id = ?", before.RowId).First(&after).Error
	rollbackVerified := !writeAttempted ||
		readErr == nil &&
			after.UserId == before.UserId &&
			after.GroupId == before.GroupId &&
			after.AssignmentState == before.AssignmentState
	var entry ServerAuditEntry
	if before.RowId != 0 {
		snapshot, attributed := peerAuditBestEffortEntry(
			operator, model.ServerAuditActionPeerAssign, &before, rowId,
		)
		if !attributed {
			return nil, outcome.txErr
		}
		entry = snapshot
	} else {
		entry = peerAuditRequested(operator, model.ServerAuditActionPeerAssign, rowId)
	}
	if organizationsFeatureEnabled() && finalOrgKnown {
		entry.OrganizationId = featureAuditOrganization(finalOrgID)
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		entry, outcome, serverAuditFailureReason(outcome.closureErr), rollbackVerified,
	))
	return nil, outcome.txErr
}
