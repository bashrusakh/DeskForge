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
	res := &model.PeerList{Peers: []*model.Peer{}}
	res.SetRequest(page, pageSize)
	tx := DB.Model(&model.Peer{}).Scopes(model.PeerCatalogScope())
	tx.Where("assignment_state = ?", model.PeerAssignmentStateVerified)
	tx.Where("user_id in (?)", userIds)
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Peers).Error; err != nil {
		return res, err
	}
	return res, nil
}

// ListByUserIdsCheckedInScope returns the catalog devices owned by userIds and
// attributed to scope. Organization scope additionally applies the derived
// peer organization filter; global scope preserves the legacy query.
func (ps *PeerService) ListByUserIdsCheckedInScope(scope Scope, userIds []uint, page, pageSize uint) (*model.PeerList, error) {
	if err := scope.Validate(); err != nil {
		return &model.PeerList{Peers: []*model.Peer{}}, err
	}
	if scope.Global {
		return ps.ListByUserIdsChecked(userIds, page, pageSize)
	}
	res := &model.PeerList{Peers: []*model.Peer{}}
	res.SetRequest(page, pageSize)
	tx, err := PeerScopeQuery(scopeSubqueryDB(DB).Model(&model.Peer{}), scope)
	if err != nil {
		return res, err
	}
	tx = tx.Scopes(model.PeerCatalogScope()).
		Where("peers.assignment_state = ?", model.PeerAssignmentStateVerified).
		Where("peers.user_id IN (?)", userIds)
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Select("peers.*").Scopes(Paginate(page, pageSize)).Find(&res.Peers).Error; err != nil {
		return res, err
	}
	return res, nil
}

// ListCheckedInScope pages peers inside scope. Organization scope uses the
// derived attribution filter; global scope preserves the legacy list.
func (ps *PeerService) ListCheckedInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.PeerList, error) {
	if err := scope.Validate(); err != nil {
		return &model.PeerList{Peers: []*model.Peer{}}, err
	}
	if scope.Global {
		return ps.ListChecked(page, pageSize, where)
	}
	res := &model.PeerList{Peers: []*model.Peer{}}
	res.SetRequest(page, pageSize)
	tx, err := PeerScopeQuery(scopeSubqueryDB(DB).Model(&model.Peer{}), scope)
	if err != nil {
		return res, err
	}
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Select("peers.*").Scopes(Paginate(page, pageSize)).Find(&res.Peers).Error; err != nil {
		return res, err
	}
	return res, nil
}

// FindByIdInScope loads the first peer row with id inside scope, returning a
// zero row for a foreign or missing peer.
func (ps *PeerService) FindByIdInScope(id string, scope Scope) *model.Peer {
	peer, err := ps.FindByIdInScopeChecked(id, scope)
	if err != nil || peer == nil {
		return &model.Peer{}
	}
	return peer
}

// FindByIdInScopeChecked loads one peer inside scope and distinguishes an
// absent or foreign row from a database failure.
func (ps *PeerService) FindByIdInScopeChecked(id string, scope Scope) (*model.Peer, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	var peer model.Peer
	if scope.Global {
		err := scopeSubqueryDB(DB).Where("id = ?", id).First(&peer).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &peer, nil
	}
	tx, err := PeerScopeQuery(scopeSubqueryDB(DB).Model(&model.Peer{}), scope)
	if err != nil {
		return nil, err
	}
	err = tx.Select("peers.*").Where("peers.id = ?", id).First(&peer).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &peer, nil
}

// PeerIDsInScope returns the subset of ids that have at least one peer row
// inside scope. Global scope treats every requested id as present.
func (ps *PeerService) PeerIDsInScope(scope Scope, ids []string) (map[string]bool, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	present := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return present, nil
	}
	if scope.Global {
		for _, id := range ids {
			present[id] = true
		}
		return present, nil
	}
	tx, err := PeerScopeQuery(scopeSubqueryDB(DB).Model(&model.Peer{}), scope)
	if err != nil {
		return nil, err
	}
	var found []string
	if err := tx.Distinct("peers.id").
		Where("peers.id IN (?)", ids).
		Pluck("peers.id", &found).Error; err != nil {
		return nil, err
	}
	for _, id := range found {
		present[id] = true
	}
	return present, nil
}

// ListPresenceRowsChecked returns the SimpleData projection columns for ids
// inside scope.
func (ps *PeerService) ListPresenceRowsChecked(scope Scope, ids []string, pageSize uint) (*model.PeerList, error) {
	if err := scope.Validate(); err != nil {
		return &model.PeerList{Peers: []*model.Peer{}}, err
	}
	res := &model.PeerList{Peers: []*model.Peer{}}
	res.SetRequest(1, pageSize)
	base, err := PeerScopeQuery(scopeSubqueryDB(DB).Model(&model.Peer{}), scope)
	if err != nil {
		return res, err
	}
	base = base.Where("peers.id IN (?)", ids)
	if err := base.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := base.Select("peers.id, peers.version, peers.match_state, peers.hbbs_online").
		Scopes(Paginate(1, pageSize)).Find(&res.Peers).Error; err != nil {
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

// matchedPeerCount is one grouped row of the complete matched set: how many
// matched peer rows carry Id.
type matchedPeerCount struct {
	Id    string `gorm:"column:id"`
	Count int64  `gorm:"column:count"`
}

// matchedPeerCountById counts the complete matched set per device Id. Rows
// outside a caller's page or batch slice still count, so truncation cannot
// make an Id with several matched rows look unique.
func matchedPeerCountById(ids []string) (map[string]int64, error) {
	counts := make(map[string]int64, len(ids))
	if len(ids) == 0 {
		return counts, nil
	}
	var rows []matchedPeerCount
	if err := DB.Model(&model.Peer{}).
		Scopes(model.PeerCatalogScope()).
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
	matched, err := matchedPeerCountById(peerIds(peers))
	if err != nil {
		return err
	}
	applyUniqueMatchedPresence(peers, matched, syncedAt, now)
	return nil
}

// ApplyUniqueMatchedPresenceInScope applies the same presence rule counting
// only matched rows inside scope.
func (ps *PeerService) ApplyUniqueMatchedPresenceInScope(scope Scope, peers []*model.Peer, syncedAt, now int64) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if scope.Global {
		return ps.ApplyUniqueMatchedPresence(peers, syncedAt, now)
	}
	matched, err := matchedPeerCountByIdInScope(scope, peerIds(peers))
	if err != nil {
		return err
	}
	applyUniqueMatchedPresence(peers, matched, syncedAt, now)
	return nil
}

func matchedPeerCountByIdInScope(scope Scope, ids []string) (map[string]int64, error) {
	counts := make(map[string]int64, len(ids))
	if len(ids) == 0 {
		return counts, nil
	}
	tx, err := PeerScopeQuery(scopeSubqueryDB(DB).Model(&model.Peer{}), scope)
	if err != nil {
		return nil, err
	}
	var rows []matchedPeerCount
	if err := tx.Scopes(model.PeerCatalogScope()).
		Select("peers.id AS id, COUNT(*) AS count").
		Where("peers.id IN (?)", ids).
		Group("peers.id").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		counts[row.Id] = row.Count
	}
	return counts, nil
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
	online := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return online, nil
	}
	syncedAt, err := model.PresenceSyncedAt(DB)
	if err != nil {
		return nil, err
	}
	var matched []model.Peer
	if err := DB.Select("id", "match_state", "hbbs_online").
		Scopes(model.PeerCatalogScope()).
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

// UniqueMatchedOnlineByIdInScope counts matched rows only inside scope.
func (ps *PeerService) UniqueMatchedOnlineByIdInScope(scope Scope, ids []string) (map[string]bool, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return ps.UniqueMatchedOnlineById(ids)
	}
	online := make(map[string]bool, len(ids))
	tx, err := PeerScopeQuery(scopeSubqueryDB(DB).Model(&model.Peer{}), scope)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return online, nil
	}
	syncedAt, err := model.PresenceSyncedAt(DB)
	if err != nil {
		return nil, err
	}
	var matched []model.Peer
	if err := tx.Select("peers.id", "peers.match_state", "peers.hbbs_online").
		Scopes(model.PeerCatalogScope()).
		Where("peers.id IN (?)", ids).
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
	deleted := make(map[string]bool)
	if len(ids) == 0 {
		return deleted, nil
	}
	var rows []struct {
		Id         string `gorm:"column:id"`
		MatchState int    `gorm:"column:match_state"`
	}
	if err := DB.Model(&model.Peer{}).
		Select("id, match_state").
		Where("id IN (?) AND match_state IN (?)", ids, []int{
			model.PeerMatchStateMatched,
			model.PeerMatchStateRegistrationGone,
		}).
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

// DeletedPeerIdsInScope reports deleted device Ids using only peer rows inside
// scope. Global scope preserves the legacy behavior.
func (ps *PeerService) DeletedPeerIdsInScope(scope Scope, ids []string) (map[string]bool, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return ps.DeletedPeerIds(ids)
	}
	tx, err := PeerScopeQuery(scopeSubqueryDB(DB).Model(&model.Peer{}), scope)
	if err != nil {
		return nil, err
	}
	deleted := make(map[string]bool)
	if len(ids) == 0 {
		return deleted, nil
	}
	var rows []struct {
		Id         string `gorm:"column:id"`
		MatchState int    `gorm:"column:match_state"`
	}
	if err := tx.Select("peers.id AS id, peers.match_state AS match_state").
		Where("peers.id IN (?) AND peers.match_state IN (?)", ids, []int{
			model.PeerMatchStateMatched,
			model.PeerMatchStateRegistrationGone,
		}).
		Group("peers.id, peers.match_state").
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
// PeerQuotaNames). An unmanaged row consumes none.
func (ps *PeerService) Create(u *model.Peer) error {
	return license().WithQuotas(PeerQuotaNames(u.UserId, u.GroupId), func() error {
		return DB.Create(u).Error
	})
}

// peerAuditEntryBase snapshots a peer row's identity for one server audit
// entry without resolving its organization attribution.
func peerAuditEntryBase(operator *model.User, action string, peer *model.Peer) ServerAuditEntry {
	objectId := peer.Id
	if objectId == "" {
		objectId = strconv.FormatUint(uint64(peer.RowId), 10)
	}
	return ServerAuditEntry{
		Operator:   operator,
		Action:     action,
		ObjectGuid: peer.Guid,
		ObjectId:   objectId,
		Result:     model.ServerAuditResultSuccess,
	}
}

// peerAuditEntryWithDB snapshots a peer row for one server audit entry and
// attributes the audit organization from the peer's derived attribution while
// organization isolation is enabled. The attribution error is returned so a
// transactional success audit fails closed instead of writing organization 0.
func peerAuditEntryWithDB(db *gorm.DB, operator *model.User, action string, peer *model.Peer) (ServerAuditEntry, error) {
	entry := peerAuditEntryBase(operator, action, peer)
	if organizationsFeatureEnabled() {
		orgID, err := PeerOrganizationID(db, peer)
		if err != nil {
			return ServerAuditEntry{}, err
		}
		entry.OrganizationId = orgID
	}
	return entry, nil
}

// peerAuditBestEffortEntryWithDB snapshots a peer for a failure or unknown
// entry without ever writing an unattributable peer as organization 0 with its
// GUID. When organization attribution fails the caller skips the best-effort
// entry and logs the failure.
func peerAuditBestEffortEntryWithDB(db *gorm.DB, operator *model.User, action string, peer *model.Peer, rowId uint) (ServerAuditEntry, bool) {
	if peer == nil || peer.RowId == 0 {
		return peerAuditRequested(operator, action, rowId), true
	}
	entry, err := peerAuditEntryWithDB(db, operator, action, peer)
	if err != nil {
		if Logger != nil {
			Logger.Warn("peer audit organization attribution unavailable", "action", action, "error", err)
		}
		return ServerAuditEntry{}, false
	}
	return entry, true
}

// peerAuditBestEffortEntry snapshots a peer using the process connection.
func peerAuditBestEffortEntry(operator *model.User, action string, peer *model.Peer, rowId uint) (ServerAuditEntry, bool) {
	return peerAuditBestEffortEntryWithDB(DB, operator, action, peer, rowId)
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
// never changed. Only a peer row owned by the operator is addressable; a
// missing or foreign row is the same not-found error and rolls the batch back.
func (ps *PeerService) RevokeUserDeviceSessions(rowId uint, operator *model.User) (int64, error) {
	return ps.RevokeUserDeviceSessionsBatch([]uint{rowId}, operator)
}

// RevokeUserDeviceSessionsForPrincipal is the request-path variant that reuses
// an already resolved principal instead of reloading the operator scope.
func (ps *PeerService) RevokeUserDeviceSessionsForPrincipal(principal *ScopedPrincipal, rowId uint, operator *model.User) (int64, error) {
	return ps.RevokeUserDeviceSessionsBatchForPrincipal(principal, []uint{rowId}, operator)
}

// RevokeUserDeviceSessionsBatch aggregates the caller's sessions for every
// requested device row and deletes exactly those token IDs in one transaction.
// Each requested row gets one audit entry carrying its revoked count; duplicate
// ids are one requested row. The audit shares the deletion transaction, so a
// failed audit write revokes nothing. A transaction error alone does not prove
// the rollback, so the post-rollback entries are verified failures or unknown
// outcomes. A requested row that no longer exists or is owned by another user
// fails the whole batch with the same not-found error and rolls back the other
// revocations, so the API answer and the audit agree instead of reporting
// success next to a not_found entry.
// Matching compares UUID representations by bytes (normalizePeerUuid), so
// base64 and legacy hex device values agree.
func (ps *PeerService) RevokeUserDeviceSessionsBatch(rowIds []uint, operator *model.User) (int64, error) {
	if operator == nil || operator.Id == 0 {
		return 0, nil
	}
	scoped := organizationsFeatureEnabled()
	var scope Scope
	if scoped {
		principal, err := ResolveScopedPrincipal(DB, operator.Id)
		if err != nil {
			return 0, err
		}
		scope = principal.Scope
	}
	return ps.revokeUserDeviceSessionsBatch(scope, scoped, rowIds, operator)
}

// RevokeUserDeviceSessionsBatchForPrincipal is the request-path batch variant
// that reuses an already resolved principal instead of reloading the scope.
func (ps *PeerService) RevokeUserDeviceSessionsBatchForPrincipal(principal *ScopedPrincipal, rowIds []uint, operator *model.User) (int64, error) {
	if operator == nil || operator.Id == 0 {
		return 0, nil
	}
	scoped := organizationsFeatureEnabled()
	var scope Scope
	if scoped {
		if !validScopedPrincipal(principal) {
			return 0, ErrScopeInvalid
		}
		scope = principal.Scope
	}
	return ps.revokeUserDeviceSessionsBatch(scope, scoped, rowIds, operator)
}

func (ps *PeerService) revokeUserDeviceSessionsBatch(scope Scope, scoped bool, rowIds []uint, operator *model.User) (int64, error) {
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
		peerQuery := tx.Model(&model.Peer{})
		if scoped && !scope.Global {
			var err error
			peerQuery, err = PeerScopeQuery(peerQuery, scope)
			if err != nil {
				return err
			}
			peerQuery = peerQuery.Select(
				"peers.row_id", "peers.id", "peers.uuid", "peers.guid",
				"peers.user_id", "peers.group_id", "peers.assignment_state",
			).Where("peers.row_id IN (?) AND peers.user_id = ?", requested, userId)
		} else {
			peerQuery = peerQuery.Select(
				"row_id", "id", "uuid", "guid", "user_id", "group_id", "assignment_state",
			).Where("row_id IN (?) AND user_id = ?", requested, userId)
		}
		var peers []model.Peer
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
			entry, err := peerAuditEntryWithDB(tx, operator, model.ServerAuditActionMySessionRevoke, &peer)
			if err != nil {
				return err
			}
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
			if snapshot, attributed := peerAuditBestEffortEntry(operator, model.ServerAuditActionMySessionRevoke, &peer, id); attributed {
				entry = snapshot
			}
		}
		entry = serverAuditFailedEntry(entry, outcome, reason, rollbackVerified)
		recordServerAuditBestEffort(entry)
	}
	return 0, outcome.txErr
}

// Update applies a full-row struct update. Alias and Note are administrator-owned
// metadata written only through UpdateAdmin, so this generic path never carries
// them even when a caller passes a bound model.
func (ps *PeerService) Update(u *model.Peer) error {
	return DB.Model(u).Omit("alias", "note").Updates(u).Error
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
	var knownPeer model.Peer
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		current := &model.Peer{}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("row_id = ?", u.RowId).First(current).Error; err != nil {
			return err
		}
		knownPeer = *current
		changed := changedPeerMetadata(current, u, hostname, username, alias, note)
		if len(changed) == 0 {
			return nil
		}
		res := tx.Model(&model.Peer{}).Where("row_id = ?", u.RowId).Updates(changes)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			// MySQL reports changed rows, not matched rows. Zero affected rows
			// with the row absent is a vanished row; with the row still present
			// the update converged on the stored values and is a no-op success.
			var exists model.Peer
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Select("row_id").Where("row_id = ?", u.RowId).First(&exists).Error; err != nil {
				return err
			}
		}
		entry, err := peerAuditEntryWithDB(tx, operator, model.ServerAuditActionPeerMetadataUpdate, current)
		if err != nil {
			return err
		}
		for _, name := range changed {
			entry.Context.State("changed", name)
		}
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	failureBase := peerAuditRequested(operator, model.ServerAuditActionPeerMetadataUpdate, u.RowId)
	if organizationsFeatureEnabled() && knownPeer.RowId != 0 {
		snapshot, attributed := peerAuditBestEffortEntry(
			operator, model.ServerAuditActionPeerMetadataUpdate, &knownPeer, u.RowId,
		)
		if !attributed {
			return outcome.txErr
		}
		failureBase = snapshot
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		failureBase,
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
