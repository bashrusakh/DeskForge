package service

import (
	"errors"
	"strconv"

	"gorm.io/gorm"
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
func (ps *PeerService) UpdateAdmin(u *model.Peer, hostname, username, alias, note *string) error {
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
	return DB.Model(&model.Peer{}).Where("row_id = ?", u.RowId).Updates(changes).Error
}
