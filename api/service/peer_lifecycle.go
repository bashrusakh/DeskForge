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
// outcome the server could not confirm. It never claims success. When the
// peer's organization attribution cannot be resolved, no unattributable entry
// is written.
func peerAuditUnknown(operator *model.User, action string, peer *model.Peer, reason string) {
	var rowId uint
	if peer != nil {
		rowId = peer.RowId
	}
	entry, attributed := peerAuditBestEffortEntry(operator, action, peer, rowId)
	if !attributed {
		return
	}
	entry.Result = model.ServerAuditResultUnknown
	entry.Context.Reason(reason)
	recordServerAuditBestEffort(entry)
}

// lockedPeerRow reads and locks one peer row inside a transaction so the
// projection and audit entry use the committed state current at write time.
func lockedPeerRow(tx *gorm.DB, rowId uint) (*model.Peer, error) {
	var peer model.Peer
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("row_id = ?", rowId).First(&peer).Error; err != nil {
		return nil, err
	}
	return &peer, nil
}

// SetHbbsStatus enables (status 0) or disables (status 1) one matched device
// registration.
//
// The command is sent first and the registration is read back; only a
// confirmed state updates the projection (hbbs_status/hbbs_status_at) and
// writes a success audit entry, in one transaction. Any unconfirmed outcome
// writes an unknown audit entry, keeps the projection unchanged and returns an
// error. Repeating the same request is idempotent: the command is applied again
// and the read-back confirms the same state.
func (ps *PeerService) SetHbbsStatus(rowId uint, status int, operator *model.User) error {
	if rowId == 0 || (status != 0 && status != 1) {
		return errors.New("invalid peer status")
	}
	var peer model.Peer
	if err := DB.Where("row_id = ?", rowId).First(&peer).Error; err != nil {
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
	var current model.Peer
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		locked, err := lockedPeerRow(tx, peer.RowId)
		if err != nil {
			return err
		}
		current = *locked
		res := tx.Model(&model.Peer{}).Where("row_id = ?", current.RowId).
			UpdateColumns(map[string]any{"hbbs_status": registration.Status, "hbbs_status_at": at})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			// MySQL reports changed rows, not matched rows: an idempotent
			// re-disable within the same second writes the stored values and
			// affects zero rows. Distinguish that no-op from a vanished row.
			var count int64
			if err := tx.Model(&model.Peer{}).Where("row_id = ?", current.RowId).Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return gorm.ErrRecordNotFound
			}
		}
		entry, err := peerAuditEntryWithDB(tx, operator, model.ServerAuditActionPeerStatus, &current)
		if err != nil {
			return err
		}
		entry.Context.Count("status", int64(registration.Status))
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	snapshot := &peer
	if current.RowId != 0 {
		snapshot = &current
	}
	// A transaction error alone does not prove the rollback: verify whether the
	// projection still carries its previous status and confirmation instant.
	// Both fields are checked because an idempotent re-disable keeps the same
	// status while still advancing the instant: comparing the status alone
	// would misreport a committed update as a verified rollback.
	var after model.Peer
	readErr := DB.Select("row_id", "hbbs_status", "hbbs_status_at").Where("row_id = ?", peer.RowId).First(&after).Error
	rollbackVerified := readErr == nil &&
		peerHbbsStatusEqual(after.HbbsStatus, snapshot.HbbsStatus) &&
		after.HbbsStatusAt == snapshot.HbbsStatusAt
	if entry, attributed := peerAuditBestEffortEntry(
		operator, model.ServerAuditActionPeerStatus, snapshot, peer.RowId,
	); attributed {
		recordServerAuditBestEffort(serverAuditFailedEntry(
			entry, outcome, serverAuditFailureReason(outcome.closureErr), rollbackVerified,
		))
	}
	return outcome.txErr
}

// DeleteDevice removes one device registration through HBBS and reconciles its
// projection row. It returns the per-row outcome; an error is the not-found or
// unconfirmed class and the row was kept on an unconfirmed result.
func (ps *PeerService) DeleteDevice(rowId uint, operator *model.User) (PeerDeleteOutcome, error) {
	outcome := ps.deleteDevice(rowId, operator)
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
// stop the others.
func (ps *PeerService) BatchDeleteDevices(rowIds []uint, operator *model.User) []PeerDeleteOutcome {
	requested := uniqueRowIds(rowIds)
	outcomes := make([]PeerDeleteOutcome, 0, len(requested))
	for _, rowId := range requested {
		outcomes = append(outcomes, ps.deleteDevice(rowId, operator))
	}
	return outcomes
}

// peerAlreadyReconciled reports whether a row already carries the management
// state a confirmed delete leaves. Flag-off keeps the legacy cleared shape:
// registration_gone with no owner, group or assignment. Flag-on tombstones
// retain their owner, group and assignment for organization attribution, so a
// registration_gone row is already reconciled; only then is a retry a no-op
// success with no command or duplicate audit entry. The presence/status
// projection is not part of the rule: the reconcile writes it atomically with
// the assignment, and it is derived diagnostic state, not assignment state.
func peerAlreadyReconciled(peer *model.Peer) bool {
	if peer.MatchState != model.PeerMatchStateRegistrationGone {
		return false
	}
	if organizationsFeatureEnabled() {
		return true
	}
	return peer.UserId == 0 && peer.GroupId == 0 &&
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
func (ps *PeerService) deleteDevice(rowId uint, operator *model.User) PeerDeleteOutcome {
	outcome := PeerDeleteOutcome{RowId: rowId}
	var peer model.Peer
	err := DB.Where("row_id = ?", rowId).First(&peer).Error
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
	if peer.Guid == nil || *peer.Guid == "" {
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
		return reconcileDeletedPeer(&outcome, &peer, operator, false)
	case PeerMutationNotFound:
		// The daemon reports the registration absent. Read it back before
		// reconciling: a stale or racing answer must not clear a live
		// assignment.
		if _, readErr := commands.PeerGetByGuid(guid); readErr == nil {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonReadBackMismatch)
		} else if !errors.Is(readErr, ErrPeerNotFound) {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed)
		}
		return reconcileDeletedPeer(&outcome, &peer, operator, true)
	default:
		return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed)
	}
}

// reconcileDeletedPeer applies one confirmed absence to the projection. The
// row update and its success audit entry share one transaction. A transaction
// error alone does not prove the rollback, so the outcome is unknown unless the
// commit is unconfirmed or every written column is verified unchanged.
func reconcileDeletedPeer(outcome *PeerDeleteOutcome, peer *model.Peer, operator *model.User, alreadyAbsent bool) PeerDeleteOutcome {
	outcome.Result = PeerDeleteResultDeleted
	outcome.Reason = ""
	if alreadyAbsent {
		outcome.Reason = ServerAuditReasonAlreadyAbsent
	}
	var current model.Peer
	txOutcome := serverAuditTransaction(func(tx *gorm.DB) error {
		locked, err := lockedPeerRow(tx, peer.RowId)
		if err != nil {
			return err
		}
		current = *locked
		updates := map[string]any{
			"match_state":    model.PeerMatchStateRegistrationGone,
			"hbbs_online":    false,
			"last_hbbs_seen": 0,
			"hbbs_status":    nil,
			"hbbs_status_at": 0,
		}
		if !organizationsFeatureEnabled() {
			updates["user_id"] = 0
			updates["group_id"] = 0
			updates["assignment_state"] = model.PeerAssignmentStateNone
		}
		res := tx.Model(&model.Peer{}).Where("row_id = ?", current.RowId).UpdateColumns(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		entry, err := peerAuditEntryWithDB(tx, operator, model.ServerAuditActionPeerDelete, &current)
		if err != nil {
			return err
		}
		if alreadyAbsent {
			entry.Context.Reason(ServerAuditReasonAlreadyAbsent)
		}
		return recordServerAudit(tx, entry)
	})
	if txOutcome.txErr == nil {
		return *outcome
	}
	snapshot := peer
	if current.RowId != 0 {
		snapshot = &current
	}
	// The registration is gone at HBBS; only the projection write is
	// ambiguous. Verify every written column before classifying the result.
	var after model.Peer
	readErr := DB.Select(
		"row_id", "user_id", "group_id", "assignment_state", "match_state",
		"hbbs_online", "last_hbbs_seen", "hbbs_status", "hbbs_status_at",
	).Where("row_id = ?", peer.RowId).First(&after).Error
	rollbackVerified := readErr == nil &&
		after.UserId == snapshot.UserId && after.GroupId == snapshot.GroupId &&
		after.AssignmentState == snapshot.AssignmentState &&
		after.MatchState == snapshot.MatchState &&
		after.HbbsOnline == snapshot.HbbsOnline &&
		after.LastHbbsSeen == snapshot.LastHbbsSeen &&
		peerHbbsStatusEqual(after.HbbsStatus, snapshot.HbbsStatus) &&
		after.HbbsStatusAt == snapshot.HbbsStatusAt
	outcome.Result = PeerDeleteResultUnknown
	switch {
	case txOutcome.commitUnconfirmed():
		outcome.Reason = ServerAuditReasonCommitUnconfirmed
	case rollbackVerified:
		outcome.Reason = serverAuditFailureReason(txOutcome.closureErr)
	default:
		outcome.Reason = ServerAuditReasonRollbackUnconfirmed
	}
	if entry, attributed := peerAuditBestEffortEntry(
		operator, model.ServerAuditActionPeerDelete, snapshot, peer.RowId,
	); attributed {
		recordServerAuditBestEffort(serverAuditFailedEntry(
			entry, txOutcome, serverAuditFailureReason(txOutcome.closureErr), rollbackVerified,
		))
	}
	return *outcome
}
