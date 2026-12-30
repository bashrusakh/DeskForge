package service

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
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
	// errPeerDeleteAuditRecoveryConflict means a tombstone whose missing
	// success audit was being recovered stopped being reconciled under lock.
	errPeerDeleteAuditRecoveryConflict = errors.New("peer delete audit recovery: peer is no longer reconciled")
)

// PeerDelete per-row result tokens.
const (
	// PeerDeleteResultDeleted means HBBS confirmed the registration is gone
	// (or a read-back confirmed it was already absent) and the projection row
	// was reconciled in the same transaction as its success audit entry.
	PeerDeleteResultDeleted = "deleted"
	// PeerDeleteResultUnknown means the deletion could not be recorded as a
	// confirmed audited success: the projection row was either kept unchanged
	// on an unconfirmed command or reconciled to the confirmed HBBS state
	// without a committed success audit entry.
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

// peerAttributionSnapshot captures the peer inputs that derive its audit
// organization. Comparing the locked/current row with the preflight snapshot
// prevents a post-command attribution failure from falling back to a stale
// preflight organization after a concurrent assignment change.
type peerAttributionSnapshot struct {
	UserId          uint
	GroupId         uint
	AssignmentState int
}

func peerAttributionOf(peer *model.Peer) peerAttributionSnapshot {
	if peer == nil {
		return peerAttributionSnapshot{}
	}
	return peerAttributionSnapshot{
		UserId: peer.UserId, GroupId: peer.GroupId, AssignmentState: peer.AssignmentState,
	}
}

func (s peerAttributionSnapshot) matches(peer *model.Peer) bool {
	return peer != nil && peerAttributionOf(peer) == s
}

// peerStatusProjectionWouldOverwriteNewer reports whether writing our status
// confirmation at instant at over current would replace a newer confirmed
// status committed after the pre-command snapshot. A later timestamp wins; at
// the same second any difference from the pre-command snapshot indicates a
// concurrent confirmation and the current row state is kept.
func peerStatusProjectionWouldOverwriteNewer(current, preflight *model.Peer, at int64) bool {
	if current == nil {
		return false
	}
	if current.HbbsStatusAt > at {
		return true
	}
	if current.HbbsStatusAt < at || preflight == nil {
		return false
	}
	return current.HbbsStatusAt != preflight.HbbsStatusAt ||
		!peerHbbsStatusEqual(current.HbbsStatus, preflight.HbbsStatus)
}

// PeerDeleteOutcome is one requested row's delete result. Reason is a fixed
// server reason class, never free text or a registration value.
type PeerDeleteOutcome struct {
	RowId  uint   `json:"row_id"`
	Id     string `json:"id,omitempty"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`

	// err carries the bounded cause of a preflight or verified-rollback
	// failure so DeleteDevice can return it instead of the generic unconfirmed
	// sentinel. It is not serialized.
	err error
}

// lifecycleCommands returns the injected seam or the local HBBS command
// client.
func (ps *PeerService) lifecycleCommands() PeerLifecycleCommands {
	if ps != nil && ps.Lifecycle != nil {
		return ps.Lifecycle
	}
	return &ServerCmdService{}
}

// peerDeleteEntryWithRowId stamps the typed row identity on admin peer_delete entries.
func peerDeleteEntryWithRowId(entry ServerAuditEntry, rowId uint) ServerAuditEntry {
	if entry.Action == model.ServerAuditActionPeerDelete && rowId != 0 {
		entry.Context.Count("row_id", int64(rowId))
	}
	return entry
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
	entry = peerDeleteEntryWithRowId(entry, rowId)
	entry.Result = model.ServerAuditResultUnknown
	entry.Context.Reason(reason)
	recordServerAuditBestEffort(entry)
}

// peerLifecycleAuditUnknown records an unknown lifecycle result using the
// current row attribution when available and a bounded fallback otherwise.
func peerLifecycleAuditUnknown(operator *model.User, action string, peer *model.Peer, rowId uint, reason string, preflight ServerAuditEntry, preflightAttribution peerAttributionSnapshot) {
	entry := peerLifecycleBestEffortEntry(operator, action, peer, rowId, preflight, preflightAttribution)
	entry = peerDeleteEntryWithRowId(entry, rowId)
	entry.Result = model.ServerAuditResultUnknown
	entry.Context.Reason(reason)
	recordServerAuditBestEffort(entry)
}

const peerLifecycleAttributionSavepoint = "peer_lifecycle_attribution"

// peerLifecycleSuccessEntry builds the success audit entry for a confirmed
// lifecycle change. The locked current row's organization attribution wins. A
// savepoint protects the in-transaction attribution query: after a failed query
// the rollback restores a PostgreSQL transaction from its aborted state before
// the fallback entry is written. The preflight organization is used only when
// the locked attribution inputs still match the preflight snapshot; otherwise
// the entry is server-level organization 0 with the peer identity instead of a
// stale organization.
func peerLifecycleSuccessEntry(db *gorm.DB, operator *model.User, action string, peer *model.Peer, preflight ServerAuditEntry, preflightAttribution peerAttributionSnapshot) (ServerAuditEntry, error) {
	if !organizationsFeatureEnabled() {
		entry, err := peerAuditEntryWithDB(db, operator, action, peer)
		return peerDeleteEntryWithRowId(entry, peer.RowId), err
	}
	if err := db.SavePoint(peerLifecycleAttributionSavepoint).Error; err != nil {
		return ServerAuditEntry{}, err
	}
	entry, err := peerAuditEntryWithDB(db, operator, action, peer)
	if err == nil {
		return peerDeleteEntryWithRowId(entry, peer.RowId), nil
	}
	if rollbackErr := db.RollbackTo(peerLifecycleAttributionSavepoint).Error; rollbackErr != nil {
		return ServerAuditEntry{}, rollbackErr
	}
	if Logger != nil {
		Logger.Warn("peer audit organization attribution unavailable; using bounded fallback", "action", action, "error", err)
	}
	entry = peerAuditEntryBase(operator, action, peer)
	if preflightAttribution.matches(peer) {
		entry.OrganizationId = preflight.OrganizationId
	}
	return peerDeleteEntryWithRowId(entry, peer.RowId), nil
}

// peerLifecycleBestEffortEntry builds a failure or unknown entry for a row
// after a confirmed HBBS command. It attributes from the current row
// attribution. When that lookup fails it keeps the preflight organization only
// if the current attribution inputs still match the preflight snapshot, and
// otherwise uses the safe requested-row fallback (organization 0, row id, no
// GUID) instead of writing a stale organization or foreign GUID.
func peerLifecycleBestEffortEntry(operator *model.User, action string, peer *model.Peer, rowId uint, preflight ServerAuditEntry, preflightAttribution peerAttributionSnapshot) ServerAuditEntry {
	if peer == nil || peer.RowId == 0 {
		return peerAuditRequested(operator, action, rowId)
	}
	if !organizationsFeatureEnabled() {
		entry, err := peerAuditEntryWithDB(DB, operator, action, peer)
		if err == nil {
			return entry
		}
		return peerAuditRequested(operator, action, rowId)
	}
	if DB == nil {
		return peerAuditRequested(operator, action, rowId)
	}
	var current model.Peer
	if err := DB.Select("user_id", "group_id", "assignment_state").
		Where("row_id = ?", peer.RowId).First(&current).Error; err != nil {
		return peerAuditRequested(operator, action, rowId)
	}
	live := *peer
	live.UserId, live.GroupId, live.AssignmentState = current.UserId, current.GroupId, current.AssignmentState
	entry, err := peerAuditEntryWithDB(DB, operator, action, &live)
	if err == nil {
		return entry
	}
	if Logger != nil {
		Logger.Warn("peer audit organization attribution unavailable; using bounded fallback", "action", action, "error", err)
	}
	if peerAttributionOf(&live) == preflightAttribution {
		entry = peerAuditEntryBase(operator, action, &live)
		entry.OrganizationId = preflight.OrganizationId
		return entry
	}
	return peerAuditRequested(operator, action, rowId)
}

// updatePeerProjectionRow applies one projection update and distinguishes a
// vanished row from MySQL's changed-rows zero-affected no-op.
func updatePeerProjectionRow(db *gorm.DB, rowId uint, updates map[string]any) error {
	res := db.Model(&model.Peer{}).Where("row_id = ?", rowId).UpdateColumns(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		var count int64
		if err := db.Model(&model.Peer{}).Where("row_id = ?", rowId).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return gorm.ErrRecordNotFound
		}
	}
	return nil
}

// deletedPeerProjectionUpdates returns the reconciled tombstone columns. The
// flag-on tombstone retains owner, group and assignment attribution.
func deletedPeerProjectionUpdates(flagOn bool) map[string]any {
	updates := map[string]any{
		"match_state":    model.PeerMatchStateRegistrationGone,
		"hbbs_online":    false,
		"last_hbbs_seen": 0,
		"hbbs_status":    nil,
		"hbbs_status_at": 0,
	}
	if !flagOn {
		updates["user_id"] = 0
		updates["group_id"] = 0
		updates["assignment_state"] = model.PeerAssignmentStateNone
	}
	return updates
}

// runConfirmedPeerLifecycleTx runs the projection+success-audit transaction
// for a command HBBS already confirmed. A verified rollback is retried once;
// if the retry also rolls back verifiably, reconcile applies the confirmed
// projection without a success audit so the projection never stays stale.
// Ambiguous commit or rollback outcomes are neither retried nor reconciled.
func runConfirmedPeerLifecycleTx(apply func(tx *gorm.DB) error, rollbackVerified func() bool, reconcile func() error) (serverAuditTxResult, bool) {
	return retryConfirmedPeerLifecycleTx(serverAuditTransaction(apply), apply, rollbackVerified, reconcile)
}

func retryConfirmedPeerLifecycleTx(outcome serverAuditTxResult, apply func(tx *gorm.DB) error, rollbackVerified func() bool, reconcile func() error) (serverAuditTxResult, bool) {
	if outcome.txErr == nil || outcome.commitUnconfirmed() || !rollbackVerified() {
		return outcome, false
	}
	outcome = serverAuditTransaction(apply)
	if outcome.txErr == nil || outcome.commitUnconfirmed() || !rollbackVerified() {
		return outcome, false
	}
	if err := reconcile(); err != nil {
		if Logger != nil {
			Logger.Warn("peer lifecycle projection reconciliation failed", "error", err)
		}
	}
	return outcome, true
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

func applyConfirmedPeerStatus(tx *gorm.DB, current *model.Peer, registration *PeerRegistration, at int64, baseline *model.Peer, operator *model.User, preflight ServerAuditEntry, preflightAttribution peerAttributionSnapshot) error {
	keptNewer := peerStatusProjectionWouldOverwriteNewer(current, baseline, at)
	if !keptNewer {
		if err := updatePeerProjectionRow(tx, current.RowId, map[string]any{
			"hbbs_status": registration.Status, "hbbs_status_at": at,
		}); err != nil {
			return err
		}
	}
	entry, err := peerLifecycleSuccessEntry(tx, operator, model.ServerAuditActionPeerStatus, current, preflight, preflightAttribution)
	if err != nil {
		return err
	}
	entry.Context.Count("status", int64(registration.Status))
	if keptNewer {
		entry.Context.State("projection", "kept_newer")
	}
	return recordServerAudit(tx, entry)
}

// SetHbbsStatus enables (status 0) or disables (status 1) one matched device
// registration.
//
// Audit attribution is preflighted before the command: when flag-on
// attribution cannot be resolved the request fails before any HBBS call or
// projection change. The peer row is locked in one transaction across command,
// read-back and projection/audit decision so concurrent status commands
// serialize in external command order. A confirmed command updates the
// projection (hbbs_status/hbbs_status_at) and writes a success audit entry in
// that transaction with locked current-row attribution. The attribution lookup
// runs under a savepoint so a failed lookup can roll back (recovering a
// PostgreSQL aborted transaction) and use the preflight organization only while
// the locked attribution inputs still match; changed attribution falls back to
// organization 0. A status projection write (apply and reconcile) never
// replaces a newer confirmed status committed after the command: the newer
// status/instant stays and the applied command is still audited as success with
// context projection=kept_newer. A verified rollback is retried once; if the
// audited transaction still fails, the projection is reconciled to the
// confirmed state without a success audit. Any unconfirmed command outcome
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
	preflight, err := peerAuditEntryWithDB(DB, operator, model.ServerAuditActionPeerStatus, &peer)
	if err != nil {
		return err
	}
	preflightAttribution := peerAttributionOf(&peer)
	guid := *peer.Guid
	commands := ps.lifecycleCommands()
	var (
		current       model.Peer
		preCommand    model.Peer
		registration  *PeerRegistration
		at            int64
		confirmed     bool
		commandErr    error
		commandReason string
	)
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		locked, err := lockedPeerRow(tx, peer.RowId)
		if err != nil {
			return err
		}
		current = *locked
		preCommand = *locked
		result, err := commands.PeerStatus(guid, status == 1)
		if err != nil {
			commandErr = err
			commandReason = ServerAuditReasonCommandUnconfirmed
			return err
		}
		if result != PeerMutationApplied {
			commandErr = fmt.Errorf("%w: hbbs answered %s", ErrPeerLifecycleUnconfirmed, result)
			commandReason = ServerAuditReasonCommandUnconfirmed
			return commandErr
		}
		registration, err = commands.PeerGetByGuid(guid)
		if err != nil {
			commandErr = err
			commandReason = ServerAuditReasonCommandUnconfirmed
			return err
		}
		if registration == nil || registration.Guid != guid || registration.Status != status {
			registration = nil
			commandErr = fmt.Errorf("%w: read back does not show status %d", ErrPeerLifecycleUnconfirmed, status)
			commandReason = ServerAuditReasonReadBackMismatch
			return commandErr
		}
		at = time.Now().Unix()
		confirmed = true
		return applyConfirmedPeerStatus(tx, locked, registration, at, &preCommand, operator, preflight, preflightAttribution)
	})
	if commandErr != nil {
		peerLifecycleAuditUnknown(operator, model.ServerAuditActionPeerStatus, &peer, peer.RowId, commandReason, preflight, preflightAttribution)
		return commandErr
	}
	if !confirmed {
		return outcome.txErr
	}
	apply := func(tx *gorm.DB) error {
		current = model.Peer{}
		locked, err := lockedPeerRow(tx, peer.RowId)
		if err != nil {
			return err
		}
		current = *locked
		return applyConfirmedPeerStatus(tx, locked, registration, at, &preCommand, operator, preflight, preflightAttribution)
	}
	// A transaction error alone does not prove the rollback: verify whether the
	// projection still carries its previous status and confirmation instant.
	// Both fields are checked because an idempotent re-disable keeps the same
	// status while still advancing the instant: comparing the status alone
	// would misreport a committed update as a verified rollback.
	verifyRollback := func() bool {
		snapshot := &peer
		if current.RowId != 0 {
			snapshot = &current
		}
		var after model.Peer
		readErr := DB.Select("row_id", "hbbs_status", "hbbs_status_at").Where("row_id = ?", peer.RowId).First(&after).Error
		return readErr == nil &&
			peerHbbsStatusEqual(after.HbbsStatus, snapshot.HbbsStatus) &&
			after.HbbsStatusAt == snapshot.HbbsStatusAt
	}
	reconcile := func() error {
		return DB.Transaction(func(tx *gorm.DB) error {
			locked, err := lockedPeerRow(tx, peer.RowId)
			if err != nil {
				return err
			}
			if peerStatusProjectionWouldOverwriteNewer(locked, &preCommand, at) {
				return nil
			}
			return updatePeerProjectionRow(tx, locked.RowId, map[string]any{
				"hbbs_status": registration.Status, "hbbs_status_at": at,
			})
		})
	}
	outcome, rollbackVerified := retryConfirmedPeerLifecycleTx(outcome, apply, verifyRollback, reconcile)
	if outcome.txErr == nil {
		return nil
	}
	snapshot := &peer
	if current.RowId != 0 {
		snapshot = &current
	}
	entry := peerLifecycleBestEffortEntry(operator, model.ServerAuditActionPeerStatus, snapshot, peer.RowId, preflight, preflightAttribution)
	recordServerAuditBestEffort(serverAuditFailedEntry(
		entry, outcome, serverAuditFailureReason(outcome.closureErr), rollbackVerified,
	))
	return outcome.txErr
}

// DeleteDevice removes one device registration through HBBS and reconciles its
// projection row. It returns the per-row outcome; an error is the not-found or
// unconfirmed class and the row was kept on an unconfirmed result.
func (ps *PeerService) DeleteDevice(rowId uint, operator *model.User) (PeerDeleteOutcome, error) {
	outcome := ps.deleteDevice(rowId, operator)
	if outcome.err != nil {
		return outcome, outcome.err
	}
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
// success with no command or duplicate audit entry, except that a tombstone
// whose latest relevant peer_delete audit row is non-success recovers that one
// missing success audit without sending a command. The presence/status projection is
// not part of the rule: the reconcile writes it atomically with the assignment,
// and it is derived diagnostic state, not assignment state.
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
func deleteUnconfirmed(outcome *PeerDeleteOutcome, peer *model.Peer, operator *model.User, reason string, preflight ServerAuditEntry, preflightAttribution peerAttributionSnapshot) PeerDeleteOutcome {
	outcome.Result = PeerDeleteResultUnknown
	outcome.Reason = reason
	peerLifecycleAuditUnknown(operator, model.ServerAuditActionPeerDelete, peer, peer.RowId, reason, preflight, preflightAttribution)
	return *outcome
}

func serverAuditContextHasField(context, field string) bool {
	for _, token := range strings.Fields(context) {
		if token == field {
			return true
		}
	}
	return false
}

func peerAuditContextRowId(context string) (string, bool) {
	for _, field := range strings.Fields(context) {
		if strings.HasPrefix(field, "row_id=") {
			return strings.TrimPrefix(field, "row_id="), true
		}
	}
	return "", false
}

func peerDeleteAuditRowMatches(peer *model.Peer, canonicalGuid *string, row model.ServerAudit) bool {
	if marker, ok := peerAuditContextRowId(row.Context); ok {
		return peer.RowId != 0 && marker == strconv.FormatUint(uint64(peer.RowId), 10)
	}
	return canonicalGuid != nil && row.ObjectGuid != nil && *row.ObjectGuid == *canonicalGuid
}

func peerDeleteAuditRowIgnored(row model.ServerAudit) bool {
	if row.Result == model.ServerAuditResultFailure &&
		serverAuditContextHasField(row.Context, "reason="+ServerAuditReasonNotFound) {
		return true
	}
	return row.Result == model.ServerAuditResultUnknown &&
		(serverAuditContextHasField(row.Context, "reason="+ServerAuditReasonCommitUnconfirmed) ||
			serverAuditContextHasField(row.Context, "reason="+ServerAuditReasonRollbackUnconfirmed))
}

// peerDeleteAuditRecoveryNeeded reports whether a reconciled tombstone has a
// non-success peer_delete row proving its success audit missing. Rows match by
// typed row_id context; legacy rows match only by canonical GUID. Rows order by
// insertion id; failure reason=not_found and ambiguous transaction outcomes
// (unknown commit_unconfirmed/rollback_unconfirmed) are ignored. Tombstones
// with no relevant rows keep the unaudited already_gone retry.
func peerDeleteAuditRecoveryNeeded(db *gorm.DB, peer *model.Peer) (bool, error) {
	if db == nil || peer == nil {
		return false, nil
	}
	rowIdText := ""
	if peer.RowId != 0 {
		rowIdText = strconv.FormatUint(uint64(peer.RowId), 10)
	}
	canonical := canonicalServerAuditGuid(peer.Guid)
	query := db.Model(&model.ServerAudit{}).Where("action = ?", model.ServerAuditActionPeerDelete)
	switch {
	case canonical != nil && rowIdText != "":
		query = query.Where("(object_guid = ? OR context LIKE ?)", *canonical, "%row_id="+rowIdText+"%")
	case canonical != nil:
		query = query.Where("object_guid = ?", *canonical)
	case rowIdText != "":
		query = query.Where("context LIKE ?", "%row_id="+rowIdText+"%")
	default:
		return false, nil
	}
	var rows []model.ServerAudit
	if err := query.Select("id", "object_guid", "result", "context").Order("id DESC").Find(&rows).Error; err != nil {
		return false, err
	}
	for _, row := range rows {
		if !peerDeleteAuditRowMatches(peer, canonical, row) || peerDeleteAuditRowIgnored(row) {
			continue
		}
		return row.Result != model.ServerAuditResultSuccess, nil
	}
	return false, nil
}

// recoverDeletedPeerAudit writes the one success peer_delete audit entry a
// reconciled tombstone is missing after its audited transaction failed. No
// HBBS command is sent; the row is locked, must still be reconciled and must
// still have no success entry before the success entry commits, so concurrent
// recovery attempts cannot both insert one.
func recoverDeletedPeerAudit(outcome PeerDeleteOutcome, peer *model.Peer, operator *model.User, preflight ServerAuditEntry, preflightAttribution peerAttributionSnapshot) PeerDeleteOutcome {
	var locked model.Peer
	apply := func(tx *gorm.DB) error {
		locked = model.Peer{}
		current, err := lockedPeerRow(tx, peer.RowId)
		if err != nil {
			return err
		}
		if !peerAlreadyReconciled(current) {
			return errPeerDeleteAuditRecoveryConflict
		}
		needsRecovery, err := peerDeleteAuditRecoveryNeeded(tx, current)
		if err != nil {
			return err
		}
		if !needsRecovery {
			return nil
		}
		locked = *current
		entry, err := peerLifecycleSuccessEntry(tx, operator, model.ServerAuditActionPeerDelete, &locked, preflight, preflightAttribution)
		if err != nil {
			return err
		}
		return recordServerAudit(tx, entry)
	}
	txOutcome := serverAuditTransaction(apply)
	if txOutcome.txErr == nil {
		outcome.Result = PeerDeleteResultDeleted
		outcome.Reason = ServerAuditReasonAlreadyGone
		outcome.err = nil
		return outcome
	}
	outcome.Result = PeerDeleteResultUnknown
	outcome.err = txOutcome.txErr
	if txOutcome.commitUnconfirmed() {
		outcome.Reason = ServerAuditReasonCommitUnconfirmed
	} else {
		outcome.Reason = serverAuditFailureReason(txOutcome.closureErr)
	}
	return outcome
}

// deleteDevice performs one row's confirmed deletion.
//
// Exact rules:
//
//   - A row already in the confirmed-delete state (peerAlreadyReconciled)
//     short-circuits to success with reason already_gone: no command is sent
//     and no second audit entry is written, because the original success entry
//     is the record of the operation. A tombstone whose latest relevant
//     peer_delete audit row is non-success writes one missing success audit in
//     a transaction under lock, again with no HBBS command.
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
		entry := peerAuditFailure(operator, model.ServerAuditActionPeerDelete, rowId, ServerAuditReasonNotFound)
		recordServerAuditBestEffort(peerDeleteEntryWithRowId(entry, rowId))
		return outcome
	}
	if err != nil {
		outcome.Result = PeerDeleteResultUnknown
		outcome.Reason = ServerAuditReasonMutationFailed
		return outcome
	}
	outcome.Id = peer.Id
	if peerAlreadyReconciled(&peer) {
		needsRecovery, auditErr := peerDeleteAuditRecoveryNeeded(DB, &peer)
		if auditErr != nil {
			outcome.Result = PeerDeleteResultUnknown
			outcome.Reason = ServerAuditReasonMutationFailed
			outcome.err = auditErr
			return outcome
		}
		if needsRecovery {
			preflight, err := peerAuditEntryWithDB(DB, operator, model.ServerAuditActionPeerDelete, &peer)
			if err != nil {
				outcome.Result = PeerDeleteResultUnknown
				outcome.Reason = ServerAuditReasonMutationFailed
				outcome.err = err
				return outcome
			}
			return recoverDeletedPeerAudit(outcome, &peer, operator, preflight, peerAttributionOf(&peer))
		}
		// Idempotent retry on a fully reconciled row: no command and no duplicate
		// audit entry.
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
	preflight, err := peerAuditEntryWithDB(DB, operator, model.ServerAuditActionPeerDelete, &peer)
	if err != nil {
		outcome.Result = PeerDeleteResultUnknown
		outcome.Reason = ServerAuditReasonMutationFailed
		outcome.err = err
		return outcome
	}
	preflightAttribution := peerAttributionOf(&peer)
	guid := *peer.Guid
	commands := ps.lifecycleCommands()
	result, err := commands.PeerDelete(guid)
	if err != nil {
		return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed, preflight, preflightAttribution)
	}
	switch result {
	case PeerMutationApplied:
		if _, readErr := commands.PeerGetByGuid(guid); readErr == nil {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonReadBackMismatch, preflight, preflightAttribution)
		} else if !errors.Is(readErr, ErrPeerNotFound) {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed, preflight, preflightAttribution)
		}
		return reconcileDeletedPeer(&outcome, &peer, operator, false, preflight, preflightAttribution)
	case PeerMutationNotFound:
		// The daemon reports the registration absent. Read it back before
		// reconciling: a stale or racing answer must not clear a live
		// assignment.
		if _, readErr := commands.PeerGetByGuid(guid); readErr == nil {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonReadBackMismatch, preflight, preflightAttribution)
		} else if !errors.Is(readErr, ErrPeerNotFound) {
			return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed, preflight, preflightAttribution)
		}
		return reconcileDeletedPeer(&outcome, &peer, operator, true, preflight, preflightAttribution)
	default:
		return deleteUnconfirmed(&outcome, &peer, operator, ServerAuditReasonCommandUnconfirmed, preflight, preflightAttribution)
	}
}

// reconcileDeletedPeer applies one confirmed absence to the projection. The
// row update and its success audit entry share one transaction, using locked
// current-row attribution with preflight fallback. A verified rollback is
// retried once; if the audited transaction still fails, a dedicated reconcile
// applies the confirmed tombstone so a projection never stays matched after
// HBBS confirmed the delete. Ambiguous commit or rollback outcomes are not
// retried or reconciled and stay unknown.
func reconcileDeletedPeer(outcome *PeerDeleteOutcome, peer *model.Peer, operator *model.User, alreadyAbsent bool, preflight ServerAuditEntry, preflightAttribution peerAttributionSnapshot) PeerDeleteOutcome {
	outcome.Result = PeerDeleteResultDeleted
	outcome.Reason = ""
	outcome.err = nil
	if alreadyAbsent {
		outcome.Reason = ServerAuditReasonAlreadyAbsent
	}
	updates := deletedPeerProjectionUpdates(organizationsFeatureEnabled())
	var current model.Peer
	apply := func(tx *gorm.DB) error {
		current = model.Peer{}
		locked, err := lockedPeerRow(tx, peer.RowId)
		if err != nil {
			return err
		}
		current = *locked
		if err := updatePeerProjectionRow(tx, current.RowId, updates); err != nil {
			return err
		}
		entry, err := peerLifecycleSuccessEntry(tx, operator, model.ServerAuditActionPeerDelete, &current, preflight, preflightAttribution)
		if err != nil {
			return err
		}
		if alreadyAbsent {
			entry.Context.Reason(ServerAuditReasonAlreadyAbsent)
		}
		return recordServerAudit(tx, entry)
	}
	// The registration is gone at HBBS; only the projection write is
	// ambiguous. Verify every written column before classifying the result.
	verifyRollback := func() bool {
		snapshot := peer
		if current.RowId != 0 {
			snapshot = &current
		}
		var after model.Peer
		readErr := DB.Select(
			"row_id", "user_id", "group_id", "assignment_state", "match_state",
			"hbbs_online", "last_hbbs_seen", "hbbs_status", "hbbs_status_at",
		).Where("row_id = ?", peer.RowId).First(&after).Error
		return readErr == nil &&
			after.UserId == snapshot.UserId && after.GroupId == snapshot.GroupId &&
			after.AssignmentState == snapshot.AssignmentState &&
			after.MatchState == snapshot.MatchState &&
			after.HbbsOnline == snapshot.HbbsOnline &&
			after.LastHbbsSeen == snapshot.LastHbbsSeen &&
			peerHbbsStatusEqual(after.HbbsStatus, snapshot.HbbsStatus) &&
			after.HbbsStatusAt == snapshot.HbbsStatusAt
	}
	reconcile := func() error {
		return updatePeerProjectionRow(DB, peer.RowId, updates)
	}
	txOutcome, rollbackVerified := runConfirmedPeerLifecycleTx(apply, verifyRollback, reconcile)
	if txOutcome.txErr == nil {
		return *outcome
	}
	snapshot := peer
	if current.RowId != 0 {
		snapshot = &current
	}
	outcome.Result = PeerDeleteResultUnknown
	switch {
	case txOutcome.commitUnconfirmed():
		outcome.Reason = ServerAuditReasonCommitUnconfirmed
	case rollbackVerified:
		outcome.Reason = serverAuditFailureReason(txOutcome.closureErr)
		outcome.err = txOutcome.txErr
	default:
		outcome.Reason = ServerAuditReasonRollbackUnconfirmed
	}
	entry := peerLifecycleBestEffortEntry(operator, model.ServerAuditActionPeerDelete, snapshot, peer.RowId, preflight, preflightAttribution)
	entry = serverAuditFailedEntry(
		entry, txOutcome, serverAuditFailureReason(txOutcome.closureErr), rollbackVerified,
	)
	recordServerAuditBestEffort(peerDeleteEntryWithRowId(entry, peer.RowId))
	return *outcome
}
