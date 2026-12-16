package service

import (
	"errors"
	"strconv"

	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

type PeerService struct {
	// ClaimLookup is the HBBS point-read seam for the pre-login device claim
	// resolver. It is nil in production, where the local loopback command
	// client is used; tests inject a fake.
	ClaimLookup PeerClaimLookup
}

// ResolveClaim correlates a client-claimed device identity with HBBS and
// ensures its projection row exists.
func (ps *PeerService) ResolveClaim(id, uuid string) (*PeerClaim, error) {
	return ResolvePeerClaim(DB, ps.claimLookup(), id, uuid)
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

// ListByUserIds id
func (ps *PeerService) ListByUserIds(userIds []uint, page, pageSize uint) (res *model.PeerList) {
	res = &model.PeerList{}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.Peer{})
	tx.Where("user_id in (?)", userIds)
	tx.Count(&res.Total)
	tx.Scopes(Paginate(page, pageSize))
	tx.Find(&res.Peers)
	return
}

func (ps *PeerService) List(page, pageSize uint, where func(tx *gorm.DB)) *model.PeerList {
	res, _ := ps.ListChecked(page, pageSize, where)
	return res
}

// ListChecked distinguishes database errors from an empty directory.
func (ps *PeerService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.PeerList, error) {
	res := &model.PeerList{Peers: []*model.Peer{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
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

// ListFilterByUserId idPeer
func (ps *PeerService) ListFilterByUserId(page, pageSize uint, where func(tx *gorm.DB), userId uint) (res *model.PeerList) {
	userWhere := func(tx *gorm.DB) {
		tx.Where("user_id = ?", userId)
		// пјЊ
		if where != nil {
			where(tx)
		}
	}
	return ps.List(page, pageSize, userWhere)
}

// Create
func (ps *PeerService) Create(u *model.Peer) error {
	res := DB.Create(u).Error
	return res
}

// peerAuditEntry snapshots a peer row for one server audit entry. The device id
// identifies the object; the row number is the fallback when it is empty.
func peerAuditEntry(operator *model.User, action string, peer *model.Peer) ServerAuditEntry {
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

// peerRowsPresent returns the requested row ids that still exist. A present
// row proves its delete did not commit; an absent row is ambiguous (committed,
// or removed by another caller).
func peerRowsPresent(rowIds []uint) map[uint]struct{} {
	present := make(map[uint]struct{}, len(rowIds))
	if len(rowIds) == 0 {
		return present
	}
	var rows []uint
	if err := DB.Model(&model.Peer{}).Where("row_id in (?)", rowIds).Pluck("row_id", &rows).Error; err != nil {
		return map[uint]struct{}{}
	}
	for _, id := range rows {
		present[id] = struct{}{}
	}
	return present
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

// Delete removes only the API projection row and records one server-observed
// audit entry for it. A device UUID is not an account identity, so this never
// revokes sessions; registration and device lifecycle belong to a later stage.
// The audit write shares the delete transaction: if it fails, the delete is
// rolled back. A transaction error alone does not prove the rollback, so the
// post-rollback entry is a verified failure or an unknown outcome.
func (ps *PeerService) Delete(u *model.Peer, operator *model.User) error {
	if u == nil || u.RowId == 0 {
		return errors.New("invalid peer")
	}
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		res := tx.Delete(u)
		if res.Error != nil {
			return res.Error
		}
		entry := peerAuditEntry(operator, model.ServerAuditActionPeerDelete, u)
		if res.RowsAffected == 0 {
			entry.Result = model.ServerAuditResultFailure
			entry.Context.Reason(ServerAuditReasonNotFound)
		}
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	_, present := peerRowsPresent([]uint{u.RowId})[u.RowId]
	entry := serverAuditFailedEntry(
		peerAuditEntry(operator, model.ServerAuditActionPeerDelete, u),
		outcome, serverAuditFailureReason(outcome.closureErr), present,
	)
	recordServerAuditBestEffort(entry)
	return outcome.txErr
}

// BatchDelete removes only the API projection rows and records one
// server-observed entry per requested row in the same transaction. A requested
// row that no longer exists is recorded as a failure, not a silent success.
// Duplicate ids are one requested row.
func (ps *PeerService) BatchDelete(ids []uint, operator *model.User) error {
	ids = uniqueRowIds(ids)
	if len(ids) == 0 {
		return nil
	}
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		for _, id := range ids {
			var peer model.Peer
			err := tx.Where("row_id = ?", id).First(&peer).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				if err := recordServerAudit(tx, peerAuditFailure(operator, model.ServerAuditActionPeerDelete, id, ServerAuditReasonNotFound)); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			res := tx.Delete(&peer)
			if res.Error != nil {
				return res.Error
			}
			entry := peerAuditEntry(operator, model.ServerAuditActionPeerDelete, &peer)
			if res.RowsAffected == 0 {
				entry.Result = model.ServerAuditResultFailure
				entry.Context.Reason(ServerAuditReasonNotFound)
			}
			if err := recordServerAudit(tx, entry); err != nil {
				return err
			}
		}
		return nil
	})
	if outcome.txErr == nil {
		return nil
	}
	reason := serverAuditFailureReason(outcome.closureErr)
	present := peerRowsPresent(ids)
	for _, id := range ids {
		_, exists := present[id]
		entry := serverAuditFailedEntry(peerAuditRequested(operator, model.ServerAuditActionPeerDelete, id), outcome, reason, exists)
		recordServerAuditBestEffort(entry)
	}
	return outcome.txErr
}

// RevokeUserDeviceSessions revokes only the operator's sessions associated
// with the device row and audits the outcome. The peer row itself is read,
// never changed.
func (ps *PeerService) RevokeUserDeviceSessions(rowId uint, operator *model.User) (int64, error) {
	return ps.RevokeUserDeviceSessionsBatch([]uint{rowId}, operator)
}

// RevokeUserDeviceSessionsBatch aggregates the caller's sessions for every
// requested device row and deletes exactly those token IDs in one transaction.
// Each requested row gets one audit entry carrying its revoked count; duplicate
// ids are one requested row. The audit shares the deletion transaction, so a
// failed audit write revokes nothing. A transaction error alone does not prove
// the rollback, so the post-rollback entries are verified failures or unknown
// outcomes. Unknown rows revoke nothing. Matching compares UUID representations
// by bytes (normalizePeerUuid), so base64 and legacy hex device values agree.
func (ps *PeerService) RevokeUserDeviceSessionsBatch(rowIds []uint, operator *model.User) (int64, error) {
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
	// inside the transaction but checked after it.
	var attemptedTokenIds []uint
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		var peers []model.Peer
		if err := tx.Select("row_id", "id", "uuid", "guid").
			Where("row_id in (?)", requested).Find(&peers).Error; err != nil {
			return err
		}
		byRow := make(map[uint]model.Peer, len(peers))
		for _, peer := range peers {
			byRow[peer.RowId] = peer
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
			peer, ok := byRow[id]
			if !ok {
				if err := recordServerAudit(tx, peerAuditFailure(operator, model.ServerAuditActionMySessionRevoke, id, ServerAuditReasonNotFound)); err != nil {
					return err
				}
				continue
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
			entry := peerAuditEntry(operator, model.ServerAuditActionMySessionRevoke, &peer)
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
		entry := serverAuditFailedEntry(peerAuditRequested(operator, model.ServerAuditActionMySessionRevoke, id), outcome, reason, rollbackVerified)
		recordServerAuditBestEffort(entry)
	}
	return 0, outcome.txErr
}

// Update
func (ps *PeerService) Update(u *model.Peer) error {
	return DB.Model(u).Updates(u).Error
}

// UpdateAdmin applies administrator-editable metadata. Pointer fields allow
// explicit clearing without changing the existing behavior for omitted fields.
// Ownership, heartbeat and other server-managed fields are not written here.
func (ps *PeerService) UpdateAdmin(u *model.Peer, hostname, username, alias *string) error {
	if u == nil || u.RowId == 0 {
		return errors.New("invalid peer")
	}
	changes := struct {
		Id       string
		Cpu      string
		Hostname *string
		Memory   string
		Os       string
		Username *string
		Uuid     string
		Version  string
		GroupId  uint
		Alias    *string
	}{
		Id: u.Id, Cpu: u.Cpu, Hostname: hostname, Memory: u.Memory,
		Os: u.Os, Username: username, Uuid: u.Uuid, Version: u.Version,
		GroupId: u.GroupId, Alias: alias,
	}
	return DB.Model(&model.Peer{}).Where("row_id = ?", u.RowId).Updates(changes).Error
}
