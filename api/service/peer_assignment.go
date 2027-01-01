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
)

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
		errors.Is(err, ErrPeerOrganizationMismatch) ||
		errors.Is(err, ErrOrganizationDisabled) ||
		errors.Is(err, ErrOrgContextDenied) ||
		errors.Is(err, ErrOrgPermissionDenied) ||
		errors.Is(err, gorm.ErrRecordNotFound)
}

func peerAssignQuotaUnits(names []string) map[string]uint64 {
	units := make(map[string]uint64, len(names))
	for _, name := range names {
		units[name]++
	}
	return units
}

// peerAssignProbe is the pre-transaction snapshot that determines the target
// organization before the organization SHARE lock is taken.
type peerAssignProbe struct {
	peer          model.Peer
	targetUserId  uint
	targetGroupId uint
	orgID         uint
}

var errPeerAssignRetry = errors.New("peer assignment state changed")

func probePeerAssign(state *gorm.DB, scope Scope, rowId uint, userId, groupId *uint) (peerAssignProbe, error) {
	var peer model.Peer
	if err := FirstInScope(state, scope, &peer, "row_id = ?", rowId); err != nil {
		return peerAssignProbe{}, err
	}
	if peer.Guid == nil || *peer.Guid == "" || peer.MatchState != model.PeerMatchStateMatched {
		return peerAssignProbe{}, ErrPeerNotMatched
	}
	targetUserId, targetGroupId := peer.UserId, peer.GroupId
	if userId != nil {
		targetUserId = *userId
	}
	if groupId != nil {
		targetGroupId = *groupId
	}
	orgID, err := resolvePeerAssignOrganization(state, scope, true, &peer, targetUserId, targetGroupId)
	if err != nil {
		return peerAssignProbe{}, err
	}
	return peerAssignProbe{peer: peer, targetUserId: targetUserId, targetGroupId: targetGroupId, orgID: orgID}, nil
}

// resolvePeerAssignOrganization validates the flag-on target user/group and
// existing peer ownership and returns the resulting organization O. An org=0
// peer is claimed only when its existing owner/group are absent or belong to O.
// Target user errors use ErrPeerAssignUserNotFound, target group errors
// ErrPeerAssignGroupNotFound, and cross-organization ownership conflicts
// ErrPeerOrganizationMismatch.
func resolvePeerAssignOrganization(db *gorm.DB, scope Scope, flagOn bool, before *model.Peer, targetUserId, targetGroupId uint) (uint, error) {
	if !flagOn || before == nil {
		return 0, nil
	}
	if !scope.Global && (before.OrganizationId == 0 || before.OrganizationId != scope.OrgId) {
		return 0, gorm.ErrRecordNotFound
	}
	var userOrg, groupOrg uint
	if targetUserId > 0 {
		var user model.User
		err := db.Select("id", "role", "org_role", "organization_id", "status").
			First(&user, targetUserId).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, ErrPeerAssignUserNotFound
		}
		if err != nil {
			return 0, err
		}
		if user.Role != model.RoleSelfService || !validOrganizationRole(user.OrgRole) ||
			user.Status != model.COMMON_STATUS_ENABLE || user.OrganizationId == 0 ||
			isGlobalStaffRole(user.Role) {
			return 0, ErrPeerAssignUserNotFound
		}
		userOrg = user.OrganizationId
	}
	if targetGroupId > 0 {
		var group model.DeviceGroup
		err := db.Select("id", "organization_id").First(&group, targetGroupId).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, ErrPeerAssignGroupNotFound
		}
		if err != nil {
			return 0, err
		}
		if group.OrganizationId == 0 {
			return 0, ErrPeerAssignGroupNotFound
		}
		groupOrg = group.OrganizationId
	}
	if before.OrganizationId > 0 {
		orgID := before.OrganizationId
		if !scope.Global && orgID != scope.OrgId {
			return 0, gorm.ErrRecordNotFound
		}
		if targetUserId > 0 && userOrg != orgID {
			return 0, ErrPeerAssignUserNotFound
		}
		if targetGroupId > 0 && groupOrg != orgID {
			return 0, ErrPeerAssignGroupNotFound
		}
		return orgID, nil
	}
	targetOrg := uint(0)
	if targetUserId > 0 {
		targetOrg = userOrg
	}
	if targetGroupId > 0 {
		if targetOrg != 0 && groupOrg != targetOrg {
			return 0, ErrPeerOrganizationMismatch
		}
		targetOrg = groupOrg
	}
	if targetOrg == 0 {
		return 0, nil
	}
	if before.UserId > 0 {
		ok, err := peerOwnerBelongsToOrganization(db, before.UserId, targetOrg)
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, ErrPeerOrganizationMismatch
		}
	}
	if before.GroupId > 0 {
		ok, err := peerGroupBelongsToOrganization(db, before.GroupId, targetOrg)
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, ErrPeerOrganizationMismatch
		}
	}
	return targetOrg, nil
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
//   - The assignment quotas (managed_devices, assignments) are checked inside
//     the transaction under the global guard when enforcement is active; the
//     quota count and the write share that transaction, so two concurrent
//     assignments cannot both pass a check that only one fits.
func (ps *PeerService) AssignDevice(rowId uint, userId, groupId *uint, operator *model.User) (*PeerAssignResult, error) {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(operator)
		if err != nil {
			return nil, err
		}
		return ps.AssignDeviceInScope(scope, rowId, userId, groupId, operator)
	}
	return ps.assignDevice(GlobalScope(), false, rowId, userId, groupId, operator)
}

// AssignDeviceInScope assigns one device inside the principal's organization
// scope. With organizations enabled the target organization SHARE lock is
// taken before the target user, group and peer locks; an org=0 peer can be
// claimed only when its existing owner/group are absent or belong to the target
// organization.
func (ps *PeerService) AssignDeviceInScope(scope Scope, rowId uint, userId, groupId *uint, operator *model.User) (*PeerAssignResult, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return ps.assignDevice(scope, organizationsFeatureEnabled(), rowId, userId, groupId, operator)
}

func (ps *PeerService) assignDevice(scope Scope, flagOn bool, rowId uint, userId, groupId *uint, operator *model.User) (*PeerAssignResult, error) {
	if rowId == 0 {
		return nil, ErrPeerAssignInvalid
	}
	for attempt := 0; attempt < 2; attempt++ {
		entPre, err := effectiveEntitlementsForTx(DB)
		if err != nil {
			return nil, err
		}
		needsGlobalGuard := entPre.Enforced
		var probe peerAssignProbe
		if flagOn {
			probe, err = probePeerAssign(DB, scope, rowId, userId, groupId)
			if err != nil {
				return nil, err
			}
		}
		var before model.Peer
		var result PeerAssignResult
		writeAttempted := false
		orgChanged := false
		outcome := serverAuditTransaction(func(tx *gorm.DB) error {
			globalGuardHeld := false
			if needsGlobalGuard {
				if err := LockMutationGuardGlobal(tx); err != nil {
					return err
				}
				globalGuardHeld = true
			}
			if flagOn {
				if probe.orgID > 0 {
					if _, err := LockOrganizationForShare(tx, probe.orgID); err != nil {
						return err
					}
				}
				if !scope.Global {
					orgID := probe.orgID
					if orgID == 0 {
						orgID = scope.OrgId
					}
					if err := requireOrgActorPermissionTx(tx, operator, orgID, model.OrgPermissionDevicesAssign); err != nil {
						return err
					}
				}
				if probe.targetUserId > 0 {
					var locked model.User
					err := tx.Select("id").
						Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
						First(&locked, probe.targetUserId).Error
					if errors.Is(err, gorm.ErrRecordNotFound) {
						return ErrPeerAssignUserNotFound
					}
					if err != nil {
						return err
					}
				}
				if probe.targetGroupId > 0 {
					var group model.DeviceGroup
					err := tx.Select("id").First(&group, probe.targetGroupId).Error
					if errors.Is(err, gorm.ErrRecordNotFound) {
						return ErrPeerAssignGroupNotFound
					}
					if err != nil {
						return err
					}
				}
			}
			peerQuery := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("row_id = ?", rowId)
			if flagOn && !scope.Global {
				peerQuery = peerQuery.Where("organization_id = ?", scope.OrgId)
			}
			if err := peerQuery.First(&before).Error; err != nil {
				return err
			}
			if before.Guid == nil || *before.Guid == "" || before.MatchState != model.PeerMatchStateMatched {
				return ErrPeerNotMatched
			}
			targetUserId, targetGroupId := before.UserId, before.GroupId
			if userId != nil {
				targetUserId = *userId
			}
			if groupId != nil {
				targetGroupId = *groupId
			}
			targetOrg := before.OrganizationId
			if flagOn {
				if before.RowId != probe.peer.RowId || before.OrganizationId != probe.peer.OrganizationId ||
					before.UserId != probe.peer.UserId || before.GroupId != probe.peer.GroupId ||
					targetUserId != probe.targetUserId || targetGroupId != probe.targetGroupId {
					return errPeerAssignRetry
				}
				targetOrg, err = resolvePeerAssignOrganization(tx, scope, true, &before, targetUserId, targetGroupId)
				if err != nil {
					return err
				}
				if targetOrg != probe.orgID {
					return errPeerAssignRetry
				}
			} else {
				if targetUserId > 0 {
					var count int64
					if err := tx.Model(&model.User{}).Where("id = ?", targetUserId).Count(&count).Error; err != nil {
						return err
					}
					if count == 0 {
						return ErrPeerAssignUserNotFound
					}
				}
				if targetGroupId > 0 {
					var count int64
					if err := tx.Model(&model.DeviceGroup{}).Where("id = ?", targetGroupId).Count(&count).Error; err != nil {
						return err
					}
					if count == 0 {
						return ErrPeerAssignGroupNotFound
					}
				}
			}
			ent, err := evaluateMutationEntitlementsTx(tx, true, globalGuardHeld)
			if err != nil {
				return err
			}
			quotaUnits := peerAssignQuotaUnits(PeerQuotaDeltaNames(&before, targetUserId, targetGroupId))
			if err := checkQuotaUnitsTx(ent, tx, quotaUnits); err != nil {
				return err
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
			orgChanged = flagOn && targetOrg != before.OrganizationId
			if targetUserId == before.UserId && targetGroupId == before.GroupId &&
				targetAssignment == before.AssignmentState && !orgChanged {
				return nil
			}
			writeAttempted = true
			updates := map[string]any{
				"user_id":          targetUserId,
				"group_id":         targetGroupId,
				"assignment_state": targetAssignment,
			}
			if orgChanged {
				updates["organization_id"] = targetOrg
			}
			updateQuery := tx.Model(&model.Peer{}).Where("row_id = ?", before.RowId)
			if flagOn {
				updateQuery = updateQuery.Where(
					"guid = ? AND match_state = ? AND organization_id = ?",
					*before.Guid, model.PeerMatchStateMatched, before.OrganizationId,
				)
				if orgChanged {
					updateQuery = updateQuery.Where("organization_id = 0")
				}
			}
			res := updateQuery.UpdateColumns(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return gorm.ErrRecordNotFound
			}
			auditPeer := before
			auditPeer.OrganizationId = targetOrg
			entry := peerAuditEntry(operator, model.ServerAuditActionPeerAssign, &auditPeer)
			if targetUserId != before.UserId {
				entry.Context.Ids("user_id", before.UserId, targetUserId)
			}
			if targetGroupId != before.GroupId {
				entry.Context.Ids("group_id", before.GroupId, targetGroupId)
			}
			if targetAssignment != before.AssignmentState {
				entry.Context.Ids("assignment_state", uint(before.AssignmentState), uint(targetAssignment))
			}
			if orgChanged {
				entry.Context.Ids("organization_id", before.OrganizationId, targetOrg)
			}
			return recordServerAudit(tx, entry)
		})
		if outcome.txErr == nil {
			return &result, nil
		}
		if errPeerAssignRetryOrGuardRetry(outcome.closureErr) && attempt == 0 {
			continue
		}
		if errors.Is(outcome.closureErr, errPeerAssignRetry) {
			return nil, ErrPeerOrganizationMismatch
		}
		if outcome.closureErr != nil && (peerAssignRejected(outcome.closureErr) || IsEntitlementError(outcome.closureErr) ||
			errors.Is(outcome.closureErr, ErrMutationGuardUnavailable) || errors.Is(outcome.closureErr, errMutationGuardRetry)) {
			return nil, outcome.closureErr
		}
		// A transaction error alone does not prove the rollback: verify that every
		// written column still carries its previous value. A transaction that
		// failed before the update attempted no write, so its rollback is trivial.
		var after model.Peer
		readErr := DB.Select("row_id", "organization_id", "user_id", "group_id", "assignment_state").
			Where("row_id = ?", before.RowId).First(&after).Error
		rollbackVerified := !writeAttempted ||
			readErr == nil &&
				after.OrganizationId == before.OrganizationId &&
				after.UserId == before.UserId &&
				after.GroupId == before.GroupId &&
				after.AssignmentState == before.AssignmentState
		entry := peerAuditEntry(operator, model.ServerAuditActionPeerAssign, &before)
		if before.RowId == 0 {
			entry = peerAuditRequested(operator, model.ServerAuditActionPeerAssign, rowId)
		}
		recordServerAuditBestEffort(serverAuditFailedEntry(
			entry, outcome, serverAuditFailureReason(outcome.closureErr), rollbackVerified,
		))
		return nil, outcome.txErr
	}
	return nil, ErrPeerOrganizationMismatch
}

func errPeerAssignRetryOrGuardRetry(err error) bool {
	return errors.Is(err, errPeerAssignRetry) || errors.Is(err, errMutationGuardRetry)
}
