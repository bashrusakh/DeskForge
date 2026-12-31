package service

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// PeerLifecycleCommands is the HBBS device lifecycle seam. ServerCmdService is
// the real implementation over the typed loopback command boundary; tests
// inject a fake so they never need a running HBBS.
type PeerLifecycleCommands interface {
	// PeerStatus writes the registration status marker (1 disabled).
	PeerStatus(guid string, disabled bool) (PeerMutationResult, error)
	// PeerDelete removes the registration.
	PeerDelete(guid string) (PeerMutationResult, error)
	// PeerGetByGuid reads the registration back, or ErrPeerNotFound.
	PeerGetByGuid(guid string) (*PeerRegistration, error)
}

// Peer lifecycle error classes. Their texts never contain a registration
// value.
var (
	// ErrPeerNotMatched rejects a device operation on a row that is not a
	// matched HBBS registration (no GUID, or another match state).
	ErrPeerNotMatched = errors.New("peer is not a matched HBBS registration")
	// ErrPeerLifecycleUnconfirmed means neither the command outcome nor its
	// read-back confirmed the requested state. The projection was not changed.
	ErrPeerLifecycleUnconfirmed = errors.New("peer lifecycle outcome unconfirmed")
)

// PeerDelete per-row result tokens.
const (
	// PeerDeleteResultDeleted means HBBS confirmed the registration is gone
	// (or a read-back confirmed it was already absent) and the projection row
	// was reconciled in the same transaction as its success audit entry.
	PeerDeleteResultDeleted = "deleted"
	// PeerDeleteResultUnknown means the deletion could not be confirmed; the
	// projection row was kept.
	PeerDeleteResultUnknown = "unknown"
	// PeerDeleteResultNotFound means the requested row does not exist.
	PeerDeleteResultNotFound = "not_found"
)

// peerHbbsStatusEqual compares two nullable status markers by value: two
// pointers to equal values are equal, and NULL equals only NULL.
func peerHbbsStatusEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// PeerDeleteOutcome is one requested row's delete result. Reason is a fixed
// server reason class, never free text or a registration value.
type PeerDeleteOutcome struct {
	RowId  uint   `json:"row_id"`
	Id     string `json:"id,omitempty"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

// lifecycleCommands returns the injected seam or the local HBBS command
// client.
func (ps *PeerService) lifecycleCommands() PeerLifecycleCommands {
	if ps != nil && ps.Lifecycle != nil {
		return ps.Lifecycle
	}
	return &ServerCmdService{}
}

// peerAuditUnknown records a best-effort unknown result for an operation whose
// outcome the server could not confirm. It never claims success.
func peerAuditUnknown(operator *model.User, action string, peer *model.Peer, reason string) {
	entry := peerAuditEntry(operator, action, peer)
	entry.Result = model.ServerAuditResultUnknown
	entry.Context.Reason(reason)
	recordServerAuditBestEffort(entry)
}

// SetHbbsStatus enables (status 0) or disables (status 1) one matched device
// registration.
//
// The command is sent first and the registration is read back; only a
// confirmed state updates the projection (hbbs_status/hbbs_status_at) and
// writes a success audit entry, in one transaction. Any unconfirmed outcome
// writes an unknown audit entry, keeps the projection unchanged and returns an
// error. Repeating the same request at an already confirmed state is an
// idempotent success without a new success audit entry.
func (ps *PeerService) SetHbbsStatus(rowId uint, status int, operator *model.User) error {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(operator)
		if err != nil {
			return err
		}
		return ps.SetHbbsStatusInScope(scope, rowId, status, operator)
	}
	return ps.setHbbsStatus(GlobalScope(), rowId, status, operator)
}

// SetHbbsStatusInScope applies the status transition only to a matched peer row
// inside scope. Foreign and absent rows return the same not-found error.
func (ps *PeerService) SetHbbsStatusInScope(scope Scope, rowId uint, status int, operator *model.User) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return ps.setHbbsStatus(scope, rowId, status, operator)
}

func (ps *PeerService) setHbbsStatus(scope Scope, rowId uint, status int, operator *model.User) error {
	if rowId == 0 || (status != 0 && status != 1) {
		return errors.New("invalid peer status")
	}
	var peer model.Peer
	if err := FirstInScope(DB, scope, &peer, "row_id = ?", rowId); err != nil {
		return err
	}
	if peer.Guid == nil || *peer.Guid == "" || peer.MatchState != model.PeerMatchStateMatched {
		return ErrPeerNotMatched
	}
	guid := *peer.Guid
	commands := ps.lifecycleCommands()
	result, err := commands.PeerStatus(guid, status == 1)
	if err != nil {
		peerAuditUnknown(operator, model.ServerAuditActionPeerStatus, &peer, ServerAuditReasonCommandUnconfirmed)
		return err
	}
	if result != PeerMutationApplied {
		peerAuditUnknown(operator, model.ServerAuditActionPeerStatus, &peer, ServerAuditReasonCommandUnconfirmed)
		return fmt.Errorf("%w: hbbs answered %s", ErrPeerLifecycleUnconfirmed, result)
	}
	registration, err := commands.PeerGetByGuid(guid)
	if err != nil {
		peerAuditUnknown(operator, model.ServerAuditActionPeerStatus, &peer, ServerAuditReasonCommandUnconfirmed)
		return err
	}
	if registration == nil || registration.Guid != guid || registration.Status != status {
		peerAuditUnknown(operator, model.ServerAuditActionPeerStatus, &peer, ServerAuditReasonReadBackMismatch)
		return fmt.Errorf("%w: read back does not show status %d", ErrPeerLifecycleUnconfirmed, status)
	}
	at := time.Now().Unix()
	writeAttempted := false
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		scoped, err := ScopeQuery(tx.Model(&model.Peer{}), scope)
		if err != nil {
			return err
		}
		var current model.Peer
		if err := scoped.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where("row_id = ? AND guid = ? AND match_state = ?", peer.RowId, guid, model.PeerMatchStateMatched).
			First(&current).Error; err != nil {
			return err
		}
		if current.HbbsStatus != nil && *current.HbbsStatus == registration.Status && current.HbbsStatusAt > 0 {
			return nil
		}
		writeAttempted = true
		updateQuery := tx.Model(&model.Peer{}).
			Where("row_id = ? AND guid = ? AND match_state = ?", peer.RowId, guid, model.PeerMatchStateMatched)
		if !scope.Global {
			updateQuery = updateQuery.Where("organization_id = ?", scope.OrgId)
		}
		res := updateQuery.UpdateColumns(map[string]any{
			"hbbs_status":    registration.Status,
			"hbbs_status_at": at,
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			countQuery, err := ScopeQuery(tx.Model(&model.Peer{}), scope)
			if err != nil {
				return err
			}
			var count int64
			if err := countQuery.
				Where("row_id = ? AND guid = ? AND match_state = ?", peer.RowId, guid, model.PeerMatchStateMatched).
				Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return gorm.ErrRecordNotFound
			}
		}
		entry := peerAuditEntry(operator, model.ServerAuditActionPeerStatus, &current)
		entry.Context.Count("status", int64(registration.Status))
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	// A transaction error alone does not prove the rollback: verify whether the
	// projection still carries its previous status and confirmation instant.
	// Both fields are checked because a committed update can leave the status
	// equal while advancing the confirmation instant.
	var after model.Peer
	readErr := DB.Select("row_id", "hbbs_status", "hbbs_status_at").Where("row_id = ?", peer.RowId).First(&after).Error
	rollbackVerified := !writeAttempted || (readErr == nil &&
		peerHbbsStatusEqual(after.HbbsStatus, peer.HbbsStatus) &&
		after.HbbsStatusAt == peer.HbbsStatusAt)
	recordServerAuditBestEffort(serverAuditFailedEntry(
		peerAuditEntry(operator, model.ServerAuditActionPeerStatus, &peer),
		outcome, serverAuditFailureReason(outcome.closureErr), rollbackVerified,
	))
	return outcome.txErr
}

// DeleteDevice removes one device registration through HBBS and reconciles its
// projection row. It returns the per-row outcome; an error is the not-found or
// unconfirmed class and the row was kept on an unconfirmed result.
func (ps *PeerService) DeleteDevice(rowId uint, operator *model.User) (PeerDeleteOutcome, error) {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(operator)
		if err != nil {
			return PeerDeleteOutcome{RowId: rowId, Result: PeerDeleteResultNotFound, Reason: ServerAuditReasonNotFound}, err
		}
		return ps.DeleteDeviceInScope(scope, rowId, operator)
	}
	return ps.deleteDeviceResult(GlobalScope(), rowId, operator)
}

// DeleteDeviceInScope removes one device registration only when its peer row
// is inside scope; foreign and absent rows return the same not-found error.
func (ps *PeerService) DeleteDeviceInScope(scope Scope, rowId uint, operator *model.User) (PeerDeleteOutcome, error) {
	if err := scope.Validate(); err != nil {
		return PeerDeleteOutcome{RowId: rowId, Result: PeerDeleteResultUnknown, Reason: ServerAuditReasonMutationFailed}, err
	}
	return ps.deleteDeviceResult(scope, rowId, operator)
}

func (ps *PeerService) deleteDeviceResult(scope Scope, rowId uint, operator *model.User) (PeerDeleteOutcome, error) {
	outcome := ps.deleteDevice(scope, rowId, operator)
	switch outcome.Result {
	case PeerDeleteResultDeleted:
		return outcome, nil
	case PeerDeleteResultNotFound:
		return outcome, fmt.Errorf("%w: peer row %d", gorm.ErrRecordNotFound, rowId)
	default:
		return outcome, fmt.Errorf("%w: peer row %d", ErrPeerLifecycleUnconfirmed, rowId)
	}
}

// BatchDeleteDevices processes every requested row independently and returns
// one outcome per unique row id in request order. One row's failure does not
// stop the others. With organizations enabled the controller uses
// BatchDeleteDevicesInScope, which rejects an invalid batch before any HBBS
// call; this legacy signature preserves flag-off partial behavior.
func (ps *PeerService) BatchDeleteDevices(rowIds []uint, operator *model.User) []PeerDeleteOutcome {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(operator)
		if err != nil {
			return nil
		}
		outcomes, err := ps.BatchDeleteDevicesInScope(scope, rowIds, operator)
		if err != nil {
			return nil
		}
		return outcomes
	}
	requested := uniqueRowIds(rowIds)
	outcomes := make([]PeerDeleteOutcome, 0, len(requested))
	for _, rowId := range requested {
		outcomes = append(outcomes, ps.deleteDevice(GlobalScope(), rowId, operator))
	}
	return outcomes
}

// BatchDeleteDevicesInScope validates every requested row exists inside scope
// before the first HBBS call. A mixed, foreign or missing batch rejects as a
// whole with no HBBS calls and no changes. A valid batch processes each row
// independently and keeps the per-row outcome shape.
func (ps *PeerService) BatchDeleteDevicesInScope(scope Scope, rowIds []uint, operator *model.User) ([]PeerDeleteOutcome, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	requested := uniqueRowIds(rowIds)
	if len(requested) > 0 {
		scoped, err := ScopeQuery(DB.Model(&model.Peer{}), scope)
		if err != nil {
			return nil, err
		}
		var found []uint
		if err := scoped.Where("row_id IN ?", requested).Pluck("row_id", &found).Error; err != nil {
			return nil, err
		}
		if len(found) != len(requested) {
			return nil, gorm.ErrRecordNotFound
		}
	}
	outcomes := make([]PeerDeleteOutcome, 0, len(requested))
	for _, rowId := range requested {
		outcomes = append(outcomes, ps.deleteDevice(scope, rowId, operator))
	}
	return outcomes, nil
}

// peerAlreadyReconciled reports whether a row already carries the management
// state a confirmed delete leaves: registration_gone with no owner, group or
// assignment. Only then is a retry a no-op success; a row that is
// registration_gone but still carries an assignment is reconciled instead of
// silently accepted. The presence/status projection is not part of the rule:
// the reconcile writes it atomically with the assignment, and it is derived
// diagnostic state, not assignment state.
func peerAlreadyReconciled(peer *model.Peer) bool {
	return peer.MatchState == model.PeerMatchStateRegistrationGone &&
		peer.UserId == 0 && peer.GroupId == 0 &&
		peer.AssignmentState == model.PeerAssignmentStateNone
}

// deleteUnconfirmed records one unknown per-row outcome. It never claims
// success and leaves the projection unchanged.
func deleteUnconfirmed(outcome *PeerDeleteOutcome, peer *model.Peer, operator *model.User, reason string) PeerDeleteOutcome {
	outcome.Result = PeerDeleteResultUnknown
	outcome.Reason = reason
	peerAuditUnknown(operator, model.ServerAuditActionPeerDelete, peer, reason)
	return *outcome
}

// deleteDevice performs one row's confirmed deletion.
//
// Exact rules:
//
//   - A row already in the confirmed-delete state (peerAlreadyReconciled)
//     short-circuits to success with reason already_gone: no command is sent
//     and no second audit entry is written, because the original success entry
//     is the record of the operation.
//   - Otherwise the HBBS command is sent and its answer is never trusted
//     alone: OK requires an absent read-back, and NOT_FOUND is read back too.
//     A NOT_FOUND answer is therefore not automatically unknown, but it is not
//     proof either. A read-back that returns the registration, or any other
//     read-back error, is an unknown outcome and the row is kept.
//   - A confirmed absence - from OK or NOT_FOUND - is reconciled the same way:
//     the row is marked registration_gone, its owner, group, assignment,
//     presence and status projection are cleared and one success audit entry is
//     written in the same transaction. Inventory, metadata and history are
//     kept. A NOT_FOUND retry whose read-back confirmed absence is audited with
//     context reason=already_absent.
//
// Tokens are never revoked here: a device UUID is not an account identity.
func (ps *PeerService) deleteDevice(scope Scope, rowId uint, operator *model.User) PeerDeleteOutcome {
	outcome := PeerDeleteOutcome{RowId: rowId}
	var peer model.Peer
	err := FirstInScope(DB, scope, &peer, "row_id = ?", rowId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		outcome.Result = PeerDeleteResultNotFound
		outcome.Reason = ServerAuditReasonNotFound
		recordServerAuditBestEffort(peerAuditFailure(operator, model.ServerAuditActionPeerDelete, rowId, ServerAuditReasonNotFound))
		return outcome
	}
	if err != nil {
		outcome.Result = PeerDeleteResultUnknown
		outcome.Reason = ServerAuditReasonMutationFailed
		return outcome
	}
	outcome.Id = peer.Id
	if peerAlreadyReconciled(&peer) {
		// Idempotent retry: no command and no duplicate audit entry.
		outcome.Result = PeerDeleteResultDeleted
		outcome.Reason = ServerAuditReasonAlreadyGone
		return outcome
	}
	if peer.Guid == nil || *peer.Guid == "" ||
		(peer.MatchState != model.PeerMatchStateMatched && peer.MatchState != model.PeerMatchStateRegistrationGone) {
		outcome.Result = PeerDeleteResultUnknown
		outcome.Reason = ServerAuditReasonNotFound
		peerAuditUnknown(operator, model.ServerAuditActionPeerDelete, &peer, ServerAuditReasonNotFound)
		return outcome
	}
	guid := *peer.Guid
	commands := ps.lifecycleCommands()
	result, err := commands.PeerDelete(guid)
	if err != nil {
		return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed)
	}
	switch result {
	case PeerMutationApplied:
		if _, readErr := commands.PeerGetByGuid(guid); readErr == nil {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonReadBackMismatch)
		} else if !errors.Is(readErr, ErrPeerNotFound) {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed)
		}
		return reconcileDeletedPeer(scope, &outcome, &peer, operator, false)
	case PeerMutationNotFound:
		// The daemon reports the registration absent. Read it back before
		// reconciling: a stale or racing answer must not clear a live
		// assignment.
		if _, readErr := commands.PeerGetByGuid(guid); readErr == nil {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonReadBackMismatch)
		} else if !errors.Is(readErr, ErrPeerNotFound) {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed)
		}
		return reconcileDeletedPeer(scope, &outcome, &peer, operator, true)
	default:
		return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed)
	}
}

// reconcileDeletedPeer applies one confirmed absence to the projection inside
// one short transaction. The row is fenced by (row_id, guid) and
// match_state IN (matched, registration_gone), the existing owner, group and
// assignment are cleared, presence/status are reset, organization ownership is
// preserved and one success audit entry is written in the same transaction. A
// concurrent retry that finds the row already reconciled returns idempotent
// success without a new audit. A transaction error alone does not prove the
// rollback, so the outcome is unknown unless the commit is unconfirmed or every
// written column is verified unchanged.
func reconcileDeletedPeer(scope Scope, outcome *PeerDeleteOutcome, peer *model.Peer, operator *model.User, alreadyAbsent bool) PeerDeleteOutcome {
	outcome.Result = PeerDeleteResultDeleted
	outcome.Reason = ""
	if alreadyAbsent {
		outcome.Reason = ServerAuditReasonAlreadyAbsent
	}
	alreadyGone := false
	guid := ""
	if peer.Guid != nil {
		guid = *peer.Guid
	}
	txOutcome := serverAuditTransaction(func(tx *gorm.DB) error {
		scoped, err := ScopeQuery(tx.Model(&model.Peer{}), scope)
		if err != nil {
			return err
		}
		var current model.Peer
		err = scoped.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where("row_id = ? AND guid = ? AND match_state IN ?", peer.RowId, guid,
				[]int{model.PeerMatchStateMatched, model.PeerMatchStateRegistrationGone}).
			First(&current).Error
		if err != nil {
			return err
		}
		if peerAlreadyReconciled(&current) {
			alreadyGone = true
			return nil
		}
		updateQuery := tx.Model(&model.Peer{}).
			Where("row_id = ? AND guid = ? AND match_state IN ?", peer.RowId, guid,
				[]int{model.PeerMatchStateMatched, model.PeerMatchStateRegistrationGone})
		if !scope.Global {
			updateQuery = updateQuery.Where("organization_id = ?", scope.OrgId)
		}
		res := updateQuery.UpdateColumns(map[string]any{
			"user_id":          0,
			"group_id":         0,
			"assignment_state": model.PeerAssignmentStateNone,
			"match_state":      model.PeerMatchStateRegistrationGone,
			"hbbs_online":      false,
			"last_hbbs_seen":   0,
			"hbbs_status":      nil,
			"hbbs_status_at":   0,
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		entry := peerAuditEntry(operator, model.ServerAuditActionPeerDelete, &current)
		if alreadyAbsent {
			entry.Context.Reason(ServerAuditReasonAlreadyAbsent)
		}
		return recordServerAudit(tx, entry)
	})
	if txOutcome.txErr == nil {
		if alreadyGone {
			outcome.Result = PeerDeleteResultDeleted
			outcome.Reason = ServerAuditReasonAlreadyGone
		}
		return *outcome
	}
	// The registration is gone at HBBS; only the projection write is
	// ambiguous. Verify every written column before classifying the result.
	var after model.Peer
	readErr := DB.Select(
		"row_id", "user_id", "group_id", "assignment_state", "match_state",
		"hbbs_online", "last_hbbs_seen", "hbbs_status", "hbbs_status_at",
	).Where("row_id = ?", peer.RowId).First(&after).Error
	rollbackVerified := readErr == nil &&
		after.UserId == peer.UserId && after.GroupId == peer.GroupId &&
		after.AssignmentState == peer.AssignmentState &&
		after.MatchState == peer.MatchState &&
		after.HbbsOnline == peer.HbbsOnline &&
		after.LastHbbsSeen == peer.LastHbbsSeen &&
		peerHbbsStatusEqual(after.HbbsStatus, peer.HbbsStatus) &&
		after.HbbsStatusAt == peer.HbbsStatusAt
	outcome.Result = PeerDeleteResultUnknown
	switch {
	case txOutcome.commitUnconfirmed():
		outcome.Reason = ServerAuditReasonCommitUnconfirmed
	case rollbackVerified:
		outcome.Reason = serverAuditFailureReason(txOutcome.closureErr)
	default:
		outcome.Reason = ServerAuditReasonRollbackUnconfirmed
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		peerAuditEntry(operator, model.ServerAuditActionPeerDelete, peer),
		txOutcome, serverAuditFailureReason(txOutcome.closureErr), rollbackVerified,
	))
	return *outcome
}
