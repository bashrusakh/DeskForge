package service

import (
	"errors"
	"strings"

	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

type PeerService struct {
}

// ErrPeerIdentityConflict means the supplied (id, uuid) pair cannot claim,
// update, or migrate an existing peer binding without violating continuity.
var ErrPeerIdentityConflict = errors.New("peer identity conflict")

// FindById id
func (ps *PeerService) FindById(id string) *model.Peer {
	p, err := ps.FindByIdChecked(id)
	if err != nil {
		return &model.Peer{}
	}
	return p
}

// FindByIdChecked distinguishes a missing peer (gorm.ErrRecordNotFound)
// from a database failure.
func (ps *PeerService) FindByIdChecked(id string) (*model.Peer, error) {
	p := &model.Peer{}
	if err := DB.Where("id = ?", id).First(p).Error; err != nil {
		return nil, err
	}
	return p, nil
}

func (ps *PeerService) FindByUuid(uuid string) *model.Peer {
	p, err := ps.FindByUuidChecked(uuid)
	if err != nil {
		return &model.Peer{}
	}
	return p
}

// FindByUuidChecked distinguishes a missing peer (gorm.ErrRecordNotFound)
// from a database failure.
func (ps *PeerService) FindByUuidChecked(uuid string) (*model.Peer, error) {
	p := &model.Peer{}
	if err := DB.Where("uuid = ?", uuid).First(p).Error; err != nil {
		return nil, err
	}
	return p, nil
}

func isPeerUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "duplicate entry") ||
		strings.Contains(msg, "duplicate key value")
}

func findPeerTx(tx *gorm.DB, column, value string) (*model.Peer, error) {
	p := &model.Peer{}
	err := tx.Where(column+" = ?", value).First(p).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func peerConditionalUpdate(tx *gorm.DB, where string, args []any, fields *model.Peer) (bool, error) {
	fields.RowId = 0
	res := tx.Model(&model.Peer{}).Where(where, args...).Updates(fields)
	if res.Error != nil {
		if isPeerUniqueViolation(res.Error) {
			return false, ErrPeerIdentityConflict
		}
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// ClaimPeerSysInfo atomically applies an unauthenticated sysinfo report.
// Updates are conditional on the stored uuid (or on it still being empty
// for a legacy first claim); a report whose uuid is held by a peer under a
// different id migrates that peer row to the supplied id, preserving its
// identity and owner, and re-points audit rows carrying the same
// (peer_id, uuid) pair. ErrPeerIdentityConflict rejects the report; other
// errors are database failures. Either way nothing is written on failure.
func (ps *PeerService) ClaimPeerSysInfo(incoming *model.Peer, candidateUserID uint) error {
	if incoming == nil || incoming.Id == "" || incoming.Uuid == "" {
		return ErrPeerIdentityConflict
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		byID, err := findPeerTx(tx, "id", incoming.Id)
		if err != nil {
			return err
		}
		if byID != nil {
			return claimExistingPeerTx(tx, byID, incoming, candidateUserID)
		}
		holder, err := findPeerTx(tx, "uuid", incoming.Uuid)
		if err != nil {
			return err
		}
		if holder != nil {
			return migratePeerIDTx(tx, holder, incoming)
		}
		created := *incoming
		created.RowId = 0
		created.UserId = candidateUserID
		if err := tx.Create(&created).Error; err != nil {
			if isPeerUniqueViolation(err) {
				return ErrPeerIdentityConflict
			}
			return err
		}
		incoming.RowId = created.RowId
		return nil
	})
}

func claimExistingPeerTx(tx *gorm.DB, existing, incoming *model.Peer, candidateUserID uint) error {
	fields := *incoming
	fields.UserId = existing.UserId
	if fields.UserId == 0 {
		fields.UserId = candidateUserID
	}
	if existing.Uuid != "" {
		if existing.Uuid != incoming.Uuid {
			return ErrPeerIdentityConflict
		}
		applied, err := peerConditionalUpdate(tx, "row_id = ? AND uuid = ?",
			[]any{existing.RowId, incoming.Uuid}, &fields)
		if err != nil {
			return err
		}
		if !applied {
			return ErrPeerIdentityConflict
		}
		return nil
	}
	holder, err := findPeerTx(tx, "uuid", incoming.Uuid)
	if err != nil {
		return err
	}
	if holder != nil && holder.RowId != existing.RowId {
		return ErrPeerIdentityConflict
	}
	applied, err := peerConditionalUpdate(tx, "row_id = ? AND uuid = ''",
		[]any{existing.RowId}, &fields)
	if err != nil {
		return err
	}
	if !applied {
		return ErrPeerIdentityConflict
	}
	return nil
}

func migratePeerIDTx(tx *gorm.DB, holder, incoming *model.Peer) error {
	fields := *incoming
	fields.UserId = holder.UserId
	applied, err := peerConditionalUpdate(tx, "row_id = ? AND uuid = ? AND id = ?",
		[]any{holder.RowId, holder.Uuid, holder.Id}, &fields)
	if err != nil {
		return err
	}
	if !applied {
		return ErrPeerIdentityConflict
	}
	if err := tx.Model(&model.AuditConn{}).
		Where("peer_id = ? AND uuid = ?", holder.Id, holder.Uuid).
		Update("peer_id", incoming.Id).Error; err != nil {
		return err
	}
	return tx.Model(&model.AuditFile{}).
		Where("peer_id = ? AND uuid = ?", holder.Id, holder.Uuid).
		Update("peer_id", incoming.Id).Error
}

// TouchPeerHeartbeat conditionally stamps last-online for the peer matching
// (id, uuid), claiming a legacy empty uuid once. The 30-second throttle is
// part of the conditional update, so concurrent heartbeats cannot regress
// or overwrite the binding. Missing or mismatched peers are a silent no-op.
func (ps *PeerService) TouchPeerHeartbeat(id, uuid, ip string, now int64) error {
	if id == "" || uuid == "" {
		return ErrPeerIdentityConflict
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		peer, err := findPeerTx(tx, "id", id)
		if err != nil {
			return err
		}
		if peer == nil {
			return nil
		}
		changes := map[string]any{
			"last_online_time": now,
			"last_online_ip":   ip,
		}
		query := tx.Model(&model.Peer{}).
			Where("row_id = ? AND last_online_time <= ?", peer.RowId, now-30)
		if peer.Uuid != "" {
			if peer.Uuid != uuid {
				return nil
			}
			query = query.Where("uuid = ?", uuid)
		} else {
			holder, err := findPeerTx(tx, "uuid", uuid)
			if err != nil {
				return err
			}
			if holder != nil && holder.RowId != peer.RowId {
				return nil
			}
			query = query.Where("uuid = ''")
			changes["uuid"] = uuid
		}
		res := query.Updates(changes)
		if res.Error != nil {
			if isPeerUniqueViolation(res.Error) {
				return ErrPeerIdentityConflict
			}
			return res.Error
		}
		return nil
	})
}

func (ps *PeerService) InfoByRowId(id uint) *model.Peer {
	p := &model.Peer{}
	DB.Where("row_id = ?", id).First(p)
	return p
}

// FindByUserIdAndUuid iduuidpeer
func (ps *PeerService) FindByUserIdAndUuid(uuid string, userId uint) *model.Peer {
	p := &model.Peer{}
	DB.Where("uuid = ? and user_id = ?", uuid, userId).First(p)
	return p
}

// UuidBindUserId id
func (ps *PeerService) UuidBindUserId(deviceId string, uuid string, userId uint) {
	peer := ps.FindByUuid(uuid)

	if peer.RowId > 0 {
		peer.UserId = userId
		ps.Update(peer)
	} else {

		/*if deviceId != "" {
			DB.Create(&model.Peer{
				Id:     deviceId,
				Uuid:   uuid,
				UserId: userId,
			})
		}*/
	}
}

// UuidUnbindUserId id,
func (ps *PeerService) UuidUnbindUserId(uuid string, userId uint) {
	peer := ps.FindByUserIdAndUuid(uuid, userId)
	if peer.RowId > 0 {
		DB.Model(peer).Update("user_id", 0)
	}
}

// EraseUserId id,
func (ps *PeerService) EraseUserId(userId uint) error {
	return DB.Model(&model.Peer{}).Where("user_id = ?", userId).Update("user_id", 0).Error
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

// Delete , token
func (ps *PeerService) Delete(u *model.Peer) error {
	uuid := u.Uuid
	err := DB.Delete(u).Error
	if err != nil {
		return err
	}
	// token
	return AllService.UserService.FlushTokenByUuid(uuid)
}

// GetUuidListByIDs idsuuid
func (ps *PeerService) GetUuidListByIDs(ids []uint) ([]string, error) {
	var uuids []string
	err := DB.Model(&model.Peer{}).
		Where("row_id in (?)", ids).
		Pluck("uuid", &uuids).Error
	var newUuids []string
	for _, uuid := range uuids {
		if uuid != "" {
			newUuids = append(newUuids, uuid)
		}
	}
	return newUuids, err
}

// BatchDelete , token
func (ps *PeerService) BatchDelete(ids []uint) error {
	uuids, err := ps.GetUuidListByIDs(ids)
	if err != nil {
		return err
	}
	err = DB.Where("row_id in (?)", ids).Delete(&model.Peer{}).Error
	if err != nil {
		return err
	}
	// token
	return AllService.UserService.FlushTokenByUuids(uuids)
}

// DeleteWithOwner  peer owned by user, with token flush in the same tx
func (ps *PeerService) DeleteWithOwner(rowId uint, userId uint) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		var peer model.Peer
		if err := tx.Where("row_id = ? AND user_id = ?", rowId, userId).First(&peer).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil // idempotent: already gone or not owned
			}
			return err
		}
		if err := tx.Delete(&peer).Error; err != nil {
			return err
		}
		if peer.Uuid != "" {
			if err := AllService.UserService.FlushTokenByUuidsTx(tx, []string{peer.Uuid}); err != nil {
				return err
			}
		}
		return nil
	})
}

// BatchDeleteByOwner  peers owned by user, with token flush in the same tx
func (ps *PeerService) BatchDeleteByOwner(rowIds []uint, userId uint) error {
	if len(rowIds) == 0 {
		return nil
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var uuids []string
		if err := tx.Model(&model.Peer{}).
			Where("row_id in (?) AND user_id = ?", rowIds, userId).
			Pluck("uuid", &uuids).Error; err != nil {
			return err
		}
		result := tx.Where("row_id in (?) AND user_id = ?", rowIds, userId).Delete(&model.Peer{})
		if result.Error != nil {
			return result.Error
		}
		var nonEmpty []string
		for _, uuid := range uuids {
			if uuid != "" {
				nonEmpty = append(nonEmpty, uuid)
			}
		}
		if err := AllService.UserService.FlushTokenByUuidsTx(tx, nonEmpty); err != nil {
			return err
		}
		return nil
	})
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
