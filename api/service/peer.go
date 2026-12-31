package service

import (
	"errors"
	"fmt"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/model"
)

type PeerService struct {
	// ClaimLookup is the HBBS point-read seam for the pre-login device claim
	// resolver and the admin registration import. It is nil in production,
	// where the local loopback command client is used; tests inject a fake.
	ClaimLookup PeerClaimLookup
	// Lifecycle is the HBBS device lifecycle command seam (status, delete and
	// read-back). It is nil in production, where the local loopback command
	// client is used; tests inject a fake.
	Lifecycle PeerLifecycleCommands
	// Heartbeats is the bounded HTTP heartbeat observation plane. Nil selects
	// the process-wide plane; tests inject their own.
	Heartbeats *HeartbeatPlane
}

// ResolveClaim correlates a client-claimed device identity with HBBS and
// ensures its projection row exists.
func (ps *PeerService) ResolveClaim(id, uuid string) (*PeerClaim, error) {
	return ResolvePeerClaim(DB, ps.claimLookup(), id, uuid)
}

// ResolveClaimGuid ensures the claimed device's projection row exists and returns its registration GUID.
func (ps *PeerService) ResolveClaimGuid(id, uuid string) (string, error) {
	return ResolvePeerClaimGuid(DB, ps.claimLookup(), id, uuid)
}

// FindClaim correlates a client-claimed device identity without creating a
// missing projection row.
func (ps *PeerService) FindClaim(id, uuid string) (*PeerClaim, error) {
	return FindPeerClaim(DB, ps.claimLookup(), id, uuid)
}

// claimLookup returns the injected lookup or the local HBBS command client.
func (ps *PeerService) claimLookup() PeerClaimLookup {
	if ps != nil && ps.ClaimLookup != nil {
		return ps.ClaimLookup
	}
	return ServerCmdRegistrationSource{Cmd: &ServerCmdService{}}
}

// RegistrationLookup exposes the HBBS point-read seam to the device
// deployment endpoint: the injected lookup in tests, the local loopback
// command client in production.
func (ps *PeerService) RegistrationLookup() PeerClaimLookup {
	return ps.claimLookup()
}

// FindById id
func (ps *PeerService) FindById(id string) *model.Peer {
	p := &model.Peer{}
	DB.Where("id = ?", id).First(p)
	return p
}
func (ps *PeerService) InfoByRowId(id uint) *model.Peer {
	p := &model.Peer{}
	DB.Where("row_id = ?", id).First(p)
	return p
}

// ListByUserIdsChecked returns catalog devices with verified assignments owned
// by the given users and distinguishes database errors from an empty catalog.
// It applies the same matched-registration scope as every other catalog list:
// quarantined/unreconciled rows with a retained legacy user_id are operator
// resolution rows, not devices.
func (ps *PeerService) ListByUserIdsChecked(userIds []uint, page, pageSize uint) (*model.PeerList, error) {
	return ps.listByUserIdsChecked(GlobalScope(), userIds, page, pageSize)
}

// ListByUserIdsInScope applies the peers.organization_id scope predicate in
// addition to the catalog matched/verified assignment checks.
func (ps *PeerService) ListByUserIdsInScope(scope Scope, userIds []uint, page, pageSize uint) (*model.PeerList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return ps.listByUserIdsChecked(scope, userIds, page, pageSize)
}

func (ps *PeerService) listByUserIdsChecked(scope Scope, userIds []uint, page, pageSize uint) (*model.PeerList, error) {
	res := &model.PeerList{Peers: []*model.Peer{}}
	res.SetRequest(page, pageSize)
	tx := DB.Model(&model.Peer{}).Scopes(model.PeerCatalogScope())
	tx.Where("assignment_state = ?", model.PeerAssignmentStateVerified)
	if !scope.Global {
		tx.Where("organization_id = ?", scope.OrgId)
	}
	tx.Where("user_id in (?)", userIds)
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Peers).Error; err != nil {
		return res, err
	}
	return res, nil
}

// ListChecked distinguishes database errors from an empty directory.
func (ps *PeerService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.PeerList, error) {
	res := &model.PeerList{Peers: []*model.Peer{}}
	res.SetRequest(page, pageSize)
	tx := DB.Model(&model.Peer{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Peers).Error; err != nil {
		return res, err
	}
	return res, nil
}

// ListInScope pages peers restricted to scope's organization_id; global scope
// preserves the legacy unfiltered listing.
func (ps *PeerService) ListInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.PeerList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return ps.ListChecked(page, pageSize, where)
	}
	return ps.ListChecked(page, pageSize, func(tx *gorm.DB) {
		tx.Where("organization_id = ?", scope.OrgId)
		if where != nil {
			where(tx)
		}
	})
}

// matchedPeerCount is one grouped row of the complete matched set: how many
// matched peer rows carry Id.
type matchedPeerCount struct {
	Id    string `gorm:"column:id"`
	Count int64  `gorm:"column:count"`
}

// matchedPeerCountById counts the complete matched set per device Id. Rows
// outside a caller's page or batch slice still count, so truncation cannot
// make an Id with several matched rows look unique.
func matchedPeerCountById(scope Scope, ids []string) (map[string]int64, error) {
	counts := make(map[string]int64, len(ids))
	if len(ids) == 0 {
		return counts, nil
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	tx := DB.Model(&model.Peer{}).Scopes(model.PeerCatalogScope())
	if !scope.Global {
		tx = tx.Where("organization_id = ?", scope.OrgId)
	}
	var rows []matchedPeerCount
	if err := tx.
		Select("id, COUNT(*) AS count").
		Where("id IN (?)", ids).
		Group("id").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		counts[row.Id] = row.Count
	}
	return counts, nil
}

// peerIds returns the distinct non-empty device Ids of peers.
func peerIds(peers []*model.Peer) []string {
	ids := make([]string, 0, len(peers))
	seen := make(map[string]struct{}, len(peers))
	for _, peer := range peers {
		if peer == nil || peer.Id == "" {
			continue
		}
		if _, ok := seen[peer.Id]; ok {
			continue
		}
		seen[peer.Id] = struct{}{}
		ids = append(ids, peer.Id)
	}
	return ids
}

// ApplyUniqueMatchedPresence sets Presence on the sole matched row for each
// device Id among peers, classified by model.PeerPresenceAt at syncedAt/now,
// and clears Presence on every other row: non-matched rows never carry
// presence, and an Id with zero or at least two matched rows is ambiguous.
// Uniqueness is counted over the complete matched set in the database, never
// only the given slice, so a paginated caller cannot make a duplicated Id look
// unique. It is response-only and never writes.
func (ps *PeerService) ApplyUniqueMatchedPresence(peers []*model.Peer, syncedAt, now int64) error {
	return ps.applyUniqueMatchedPresence(GlobalScope(), peers, syncedAt, now)
}

// ApplyUniqueMatchedPresenceInScope counts uniqueness only over matched rows
// in scope, so a foreign organization's row cannot make a device ambiguous.
func (ps *PeerService) ApplyUniqueMatchedPresenceInScope(scope Scope, peers []*model.Peer, syncedAt, now int64) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return ps.applyUniqueMatchedPresence(scope, peers, syncedAt, now)
}

func (ps *PeerService) applyUniqueMatchedPresence(scope Scope, peers []*model.Peer, syncedAt, now int64) error {
	matched, err := matchedPeerCountById(scope, peerIds(peers))
	if err != nil {
		return err
	}
	applyUniqueMatchedPresence(peers, matched, syncedAt, now)
	return nil
}

// applyUniqueMatchedPresence classifies peers using matched, the number of
// matched rows per device Id over the complete matched set.
func applyUniqueMatchedPresence(peers []*model.Peer, matched map[string]int64, syncedAt, now int64) {
	for _, peer := range peers {
		if peer == nil {
			continue
		}
		if peer.MatchState == model.PeerMatchStateMatched && matched[peer.Id] == 1 {
			peer.Presence = model.PeerPresenceAt(*peer, syncedAt, now)
		} else {
			peer.Presence = ""
		}
	}
}

// UniqueMatchedOnlineById reports, per device Id, whether the Id's exactly
// one matched registration is online at the singleton snapshot. Ids with
// zero or several matched rows, or a stale snapshot, are absent or false.
// One snapshot read and one matched-only query serve the whole batch; that
// query is the complete matched set, so its per-Id counts are the uniqueness
// rule.
func (ps *PeerService) UniqueMatchedOnlineById(ids []string) (map[string]bool, error) {
	return ps.uniqueMatchedOnlineById(GlobalScope(), ids)
}

// UniqueMatchedOnlineByIdInScope applies the organization predicate to the
// complete matched set used for uniqueness and presence.
func (ps *PeerService) UniqueMatchedOnlineByIdInScope(scope Scope, ids []string) (map[string]bool, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return ps.uniqueMatchedOnlineById(scope, ids)
}

func (ps *PeerService) uniqueMatchedOnlineById(scope Scope, ids []string) (map[string]bool, error) {
	online := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return online, nil
	}
	syncedAt, err := model.PresenceSyncedAt(DB)
	if err != nil {
		return nil, err
	}
	tx := DB.Select("id", "match_state", "hbbs_online").Scopes(model.PeerCatalogScope())
	if !scope.Global {
		tx = tx.Where("organization_id = ?", scope.OrgId)
	}
	var matched []model.Peer
	if err := tx.
		Where("id IN (?)", ids).
		Find(&matched).Error; err != nil {
		return nil, err
	}
	peers := make([]*model.Peer, len(matched))
	matchedCount := make(map[string]int64, len(matched))
	for i := range matched {
		peers[i] = &matched[i]
		matchedCount[matched[i].Id]++
	}
	applyUniqueMatchedPresence(peers, matchedCount, syncedAt, model.PeerPresenceNow())
	for _, peer := range peers {
		if peer.Presence != "" {
			online[peer.Id] = peer.Presence == model.PeerPresenceOnline
		}
	}
	return online, nil
}

// DeletedPeerIds reports the device Ids whose peer registration is deleted: a
// registration_gone row exists and no matched row does. The complete peer set
// for the requested Ids is read in one grouped query; Ids without a peer row,
// or with only quarantined/unreconciled rows, are absent from the result.
func (ps *PeerService) DeletedPeerIds(ids []string) (map[string]bool, error) {
	return ps.deletedPeerIds(GlobalScope(), ids)
}

// DeletedPeerIdsInScope computes the deleted marker from peer rows in scope.
func (ps *PeerService) DeletedPeerIdsInScope(scope Scope, ids []string) (map[string]bool, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return ps.deletedPeerIds(scope, ids)
}

func (ps *PeerService) deletedPeerIds(scope Scope, ids []string) (map[string]bool, error) {
	deleted := make(map[string]bool)
	if len(ids) == 0 {
		return deleted, nil
	}
	var rows []struct {
		Id         string `gorm:"column:id"`
		MatchState int    `gorm:"column:match_state"`
	}
	tx := DB.Model(&model.Peer{}).
		Select("id, match_state").
		Where("id IN (?) AND match_state IN (?)", ids, []int{
			model.PeerMatchStateMatched,
			model.PeerMatchStateRegistrationGone,
		})
	if !scope.Global {
		tx = tx.Where("organization_id = ?", scope.OrgId)
	}
	if err := tx.
		Group("id, match_state").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	matched := make(map[string]bool, len(rows))
	gone := make(map[string]bool, len(rows))
	for _, row := range rows {
		switch row.MatchState {
		case model.PeerMatchStateMatched:
			matched[row.Id] = true
		case model.PeerMatchStateRegistrationGone:
			gone[row.Id] = true
		}
	}
	for id := range gone {
		if !matched[id] {
			deleted[id] = true
		}
	}
	return deleted, nil
}

// Create inserts a peer row, enforcing the quotas the row consumes (see
// PeerQuotaNames). An unmanaged row consumes none and takes no quota guard.
// A legacy-created row is unassigned (organization_id = 0); organization
// ownership is set only by the peer organization state machine.
func (ps *PeerService) Create(u *model.Peer) error {
	if u == nil {
		return errors.New("invalid peer")
	}
	u.OrganizationId = 0
	names := PeerQuotaNames(u.UserId, u.GroupId)
	if len(names) == 0 {
		return DB.Create(u).Error
	}
	return withGlobalQuotaMutation(DB, func(tx *gorm.DB, ent Entitlements) error {
		if err := checkQuotaNamesTx(ent, tx, names); err != nil {
			return err
		}
		return tx.Create(u).Error
	})
}

// FindByRowIdInScope loads one peer row inside scope. Foreign and absent rows
// return the same gorm.ErrRecordNotFound.
func (ps *PeerService) FindByRowIdInScope(scope Scope, rowId uint) (*model.Peer, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if rowId == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	peer := &model.Peer{}
	if err := FirstInScope(DB, scope, peer, "row_id = ?", rowId); err != nil {
		return nil, err
	}
	return peer, nil
}

// peerAuditEntry snapshots a peer row for one server audit entry. The device id
// identifies the object; the row number is the fallback when it is empty. The
// entry is attributed to the peer's organization at event time (0 when the
// peer is unassigned).
func peerAuditEntry(operator *model.User, action string, peer *model.Peer) ServerAuditEntry {
	objectId := peer.Id
	if objectId == "" {
		objectId = strconv.FormatUint(uint64(peer.RowId), 10)
	}
	return ServerAuditEntry{
		OrganizationId: peer.OrganizationId,
		Operator:       operator,
		Action:         action,
		ObjectGuid:     peer.Guid,
		ObjectId:       objectId,
		Result:         model.ServerAuditResultSuccess,
	}
}

// mySessionRevokeAuditEntry attributes a session revoke audit to the peer's
// organization (0 for an unassigned peer). Other peer actions keep their
// generic helper so their attribution can evolve separately.
func mySessionRevokeAuditEntry(operator *model.User, peer *model.Peer) ServerAuditEntry {
	entry := peerAuditEntry(operator, model.ServerAuditActionMySessionRevoke, peer)
	entry.OrganizationId = peer.OrganizationId
	return entry
}

// peerAuditRequested is the entry for a requested row without a peer
// snapshot.
func peerAuditRequested(operator *model.User, action string, rowId uint) ServerAuditEntry {
	return ServerAuditEntry{
		Operator: operator,
		Action:   action,
		ObjectId: strconv.FormatUint(uint64(rowId), 10),
	}
}

// peerAuditFailure is the failure entry for a requested row without a peer
// snapshot.
func peerAuditFailure(operator *model.User, action string, rowId uint, reason string) ServerAuditEntry {
	entry := peerAuditRequested(operator, action, rowId)
	entry.Result = model.ServerAuditResultFailure
	entry.Context.Reason(reason)
	return entry
}

// uniqueRowIds drops duplicate requested row ids, keeping the first occurrence
// order, so one requested row produces at most one audit entry.
func uniqueRowIds(ids []uint) []uint {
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

// tokenRollbackVerified reports whether every token the failed transaction
// attempted to delete still exists. A missing token is ambiguous: the revoke
// may have committed, or another caller removed the session.
func tokenRollbackVerified(tokenIds []uint) bool {
	if len(tokenIds) == 0 {
		return true
	}
	var present int64
	if err := DB.Model(&model.UserToken{}).Where("id in (?)", tokenIds).Count(&present).Error; err != nil {
		return false
	}
	return present == int64(len(tokenIds))
}

// accountRollbackVerified reports whether the account row still exists. A
// present row proves the deletion did not commit; an absent row is ambiguous.
func accountRollbackVerified(id uint) bool {
	var count int64
	if err := DB.Model(&model.User{}).Where("id = ?", id).Count(&count).Error; err != nil {
		return false
	}
	return count > 0
}

// RevokeUserDeviceSessions revokes only the operator's sessions associated
// with the device row and audits the outcome. The peer row itself is read,
// never changed. A requested row that no longer exists is an error, matching
// the not_found audit entry written for it: the API never reports success for
// a row it did not find.
func (ps *PeerService) RevokeUserDeviceSessions(rowId uint, operator *model.User) (int64, error) {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(operator)
		if err != nil {
			return 0, err
		}
		return ps.RevokeUserDeviceSessionsOwnedInScope(scope, rowId, operator)
	}
	return ps.revokeUserDeviceSessionsBatch(Scope{}, false, []uint{rowId}, operator)
}

// RevokeUserDeviceSessionsOwnedInScope revokes only rows owned by the operator
// and belonging to the actor's organization.
func (ps *PeerService) RevokeUserDeviceSessionsOwnedInScope(scope Scope, rowId uint, operator *model.User) (int64, error) {
	if err := scope.Validate(); err != nil {
		return 0, err
	}
	return ps.revokeUserDeviceSessionsBatch(scope, true, []uint{rowId}, operator)
}

// RevokeUserDeviceSessionsBatch aggregates the caller's sessions for every
// requested device row and deletes exactly those token IDs in one transaction.
// Each requested row gets one audit entry carrying its revoked count; duplicate
// ids are one requested row. The audit shares the deletion transaction, so a
// failed audit write revokes nothing. A transaction error alone does not prove
// the rollback, so the post-rollback entries are verified failures or unknown
// outcomes. A requested row that no longer exists fails the whole batch with a
// not-found error and rolls back the other revocations, so the API answer and
// the audit agree instead of reporting success next to a not_found entry.
// Matching compares UUID representations by bytes (normalizePeerUuid), so
// base64 and legacy hex device values agree.
func (ps *PeerService) RevokeUserDeviceSessionsBatch(rowIds []uint, operator *model.User) (int64, error) {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(operator)
		if err != nil {
			return 0, err
		}
		return ps.RevokeUserDeviceSessionsBatchOwnedInScope(scope, rowIds, operator)
	}
	return ps.revokeUserDeviceSessionsBatch(Scope{}, false, rowIds, operator)
}

// RevokeUserDeviceSessionsBatchOwnedInScope validates that every requested row
// is owned by the actor and belongs to its scope before revoking any session;
// a mixed batch rejects with no changes.
func (ps *PeerService) RevokeUserDeviceSessionsBatchOwnedInScope(scope Scope, rowIds []uint, operator *model.User) (int64, error) {
	if err := scope.Validate(); err != nil {
		return 0, err
	}
	return ps.revokeUserDeviceSessionsBatch(scope, true, rowIds, operator)
}

func (ps *PeerService) revokeUserDeviceSessionsBatch(scope Scope, enforceOwner bool, rowIds []uint, operator *model.User) (int64, error) {
	if operator == nil || operator.Id == 0 {
		return 0, nil
	}
	requested := uniqueRowIds(rowIds)
	if len(requested) == 0 {
		return 0, nil
	}
	userId := operator.Id
	var revoked int64
	// attemptedTokenIds is the rollback verification state: it is captured
	// inside the transaction but checked after it. peerSnapshots keeps the
	// identity read inside the transaction so a post-rollback entry can still
	// carry the known GUID/device id instead of only the row number.
	var attemptedTokenIds []uint
	peerSnapshots := make(map[uint]model.Peer, len(requested))
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		var peers []model.Peer
		peerQuery := tx.Select("row_id", "id", "uuid", "guid", "organization_id").Where("row_id in (?)", requested)
		if enforceOwner {
			peerQuery = peerQuery.Where("user_id = ?", userId)
			if !scope.Global {
				peerQuery = peerQuery.Where("organization_id = ?", scope.OrgId)
			}
		}
		if err := peerQuery.Find(&peers).Error; err != nil {
			return err
		}
		for _, peer := range peers {
			peerSnapshots[peer.RowId] = peer
		}
		var tokens []model.UserToken
		if err := tx.Select("id", "device_uuid").Where("user_id = ?", userId).Find(&tokens).Error; err != nil {
			return err
		}
		tokenIdsByDevice := make(map[string][]uint, len(tokens))
		for _, token := range tokens {
			normalized, err := normalizePeerUuid(token.DeviceUuid)
			if err != nil || normalized == "" {
				continue
			}
			tokenIdsByDevice[normalized] = append(tokenIdsByDevice[normalized], token.Id)
		}
		for _, id := range requested {
			peer, ok := peerSnapshots[id]
			if !ok {
				// The row vanished; the whole batch fails so no success
				// answer is returned next to a not_found audit entry.
				return fmt.Errorf("%w: peer row %d", gorm.ErrRecordNotFound, id)
			}
			var ids []uint
			if normalized, err := normalizePeerUuid(peer.Uuid); err == nil && normalized != "" {
				ids = tokenIdsByDevice[normalized]
				delete(tokenIdsByDevice, normalized)
			}
			var count int64
			if len(ids) > 0 {
				res := tx.Where("user_id = ? AND id in (?)", userId, ids).Delete(&model.UserToken{})
				if res.Error != nil {
					return res.Error
				}
				count = res.RowsAffected
				attemptedTokenIds = append(attemptedTokenIds, ids...)
			}
			revoked += count
			entry := mySessionRevokeAuditEntry(operator, &peer)
			entry.Context.Count("revoked", count)
			if err := recordServerAudit(tx, entry); err != nil {
				return err
			}
		}
		return nil
	})
	if outcome.txErr == nil {
		return revoked, nil
	}
	reason := serverAuditFailureReason(outcome.closureErr)
	rollbackVerified := tokenRollbackVerified(attemptedTokenIds)
	for _, id := range requested {
		entry := peerAuditRequested(operator, model.ServerAuditActionMySessionRevoke, id)
		if peer, ok := peerSnapshots[id]; ok {
			entry = mySessionRevokeAuditEntry(operator, &peer)
		}
		entry = serverAuditFailedEntry(entry, outcome, reason, rollbackVerified)
		recordServerAuditBestEffort(entry)
	}
	return 0, outcome.txErr
}

// Update applies an explicit allowlist of telemetry/inventory columns. Identity,
// projection state, organization ownership, owner/group assignment and the
// administrator-owned Alias/Note metadata are never written through this
// generic path even when a caller passes a bound model.
func (ps *PeerService) Update(u *model.Peer) error {
	if u == nil || u.RowId == 0 {
		return errors.New("invalid peer")
	}
	updates := map[string]any{}
	for _, field := range []struct {
		column string
		value  string
	}{
		{"cpu", u.Cpu},
		{"hostname", u.Hostname},
		{"memory", u.Memory},
		{"os", u.Os},
		{"username", u.Username},
		{"version", u.Version},
		{"last_online_ip", u.LastOnlineIp},
	} {
		if field.value != "" {
			updates[field.column] = field.value
		}
	}
	if u.LastOnlineTime != 0 {
		updates["last_online_time"] = u.LastOnlineTime
	}
	if u.LastSysinfoAt != 0 {
		updates["last_sysinfo_at"] = u.LastSysinfoAt
	}
	if len(updates) == 0 {
		return nil
	}
	return DB.Model(&model.Peer{}).Where("row_id = ?", u.RowId).UpdateColumns(updates).Error
}

// UpdateAdmin applies administrator-editable metadata. Pointer fields allow
// explicit clearing without changing the existing behavior for omitted fields.
// Alias (the administrator display name) and Note are administrator-owned
// metadata: this is their only writer, and client telemetry (sysinfo,
// heartbeat, audit) and CSV import never change them. The registration identity
// (Id, Uuid), the device group (GroupId, changed only through the audited
// assignment path) and every server-managed projection field (Guid,
// MatchState, QuarantineReason, AssignmentState, Hbbs*) are not written here:
// HBBS owns the identity and the projection owns its own state.
// One peer_metadata_update audit entry records the operator, the stored device
// identity and the changed field names (never their values) in the same
// transaction as the update.
func (ps *PeerService) UpdateAdmin(u *model.Peer, hostname, username, alias, note *string, operator *model.User) error {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(operator)
		if err != nil {
			return err
		}
		return ps.UpdateAdminInScope(scope, u, hostname, username, alias, note, operator)
	}
	return ps.updateAdmin(GlobalScope(), u, hostname, username, alias, note, operator)
}

// UpdateAdminInScope applies administrator-editable metadata only to a peer
// row inside scope. Foreign and absent rows return the same not-found error.
func (ps *PeerService) UpdateAdminInScope(scope Scope, u *model.Peer, hostname, username, alias, note *string, operator *model.User) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return ps.updateAdmin(scope, u, hostname, username, alias, note, operator)
}

func (ps *PeerService) updateAdmin(scope Scope, u *model.Peer, hostname, username, alias, note *string, operator *model.User) error {
	if u == nil || u.RowId == 0 {
		return errors.New("invalid peer")
	}
	changes := struct {
		Cpu      string
		Hostname *string
		Memory   string
		Os       string
		Username *string
		Version  string
		Alias    *string
		Note     *string
	}{
		Cpu: u.Cpu, Hostname: hostname, Memory: u.Memory,
		Os: u.Os, Username: username, Version: u.Version, Alias: alias, Note: note,
	}
	var knownOrg uint
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		scoped, err := ScopeQuery(tx.Model(&model.Peer{}), scope)
		if err != nil {
			return err
		}
		current := &model.Peer{}
		if err := scoped.Where("row_id = ?", u.RowId).First(current).Error; err != nil {
			return err
		}
		knownOrg = current.OrganizationId
		changed := changedPeerMetadata(current, u, hostname, username, alias, note)
		if len(changed) == 0 {
			return nil
		}
		scoped, err = ScopeQuery(tx.Model(&model.Peer{}), scope)
		if err != nil {
			return err
		}
		res := scoped.Where("row_id = ?", u.RowId).Updates(changes)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			// MySQL reports changed rows, not matched rows. Zero affected rows
			// with the row absent is a vanished row; with the row still present
			// the update converged on the stored values and is a no-op success.
			scoped, err = ScopeQuery(tx.Model(&model.Peer{}), scope)
			if err != nil {
				return err
			}
			var exists model.Peer
			if err := scoped.Clauses(clause.Locking{Strength: "UPDATE"}).
				Select("row_id").Where("row_id = ?", u.RowId).First(&exists).Error; err != nil {
				return err
			}
		}
		entry := peerAuditEntry(operator, model.ServerAuditActionPeerMetadataUpdate, current)
		for _, name := range changed {
			entry.Context.State("changed", name)
		}
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	failure := peerAuditRequested(operator, model.ServerAuditActionPeerMetadataUpdate, u.RowId)
	failure.OrganizationId = knownOrg
	recordServerAuditBestEffort(serverAuditFailedEntry(
		failure,
		outcome, serverAuditFailureReason(outcome.closureErr),
		errors.Is(outcome.closureErr, gorm.ErrRecordNotFound),
	))
	return outcome.txErr
}

// changedPeerMetadata returns the names of the columns the admin update
// actually changes. It mirrors GORM's struct-update zero rules: a non-pointer
// string is written only when non-empty, a pointer only when non-nil. Names
// only: values are never part of an audit row.
func changedPeerMetadata(current, u *model.Peer, hostname, username, alias, note *string) []string {
	var names []string
	add := func(name string, changed bool) {
		if changed {
			names = append(names, name)
		}
	}
	add("cpu", u.Cpu != "" && u.Cpu != current.Cpu)
	add("hostname", hostname != nil && *hostname != current.Hostname)
	add("memory", u.Memory != "" && u.Memory != current.Memory)
	add("os", u.Os != "" && u.Os != current.Os)
	add("username", username != nil && *username != current.Username)
	add("version", u.Version != "" && u.Version != current.Version)
	add("alias", alias != nil && *alias != current.Alias)
	add("note", note != nil && *note != current.Note)
	return names
}
