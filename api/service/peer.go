package service

import (
	"errors"

	"rustdesk-server/api/model"
	"gorm.io/gorm"
)

type PeerService struct {
}

// FindById id
func (ps *PeerService) FindById(id string) *model.Peer {
	p := &model.Peer{}
	DB.Where("id = ?", id).First(p)
	return p
}
func (ps *PeerService) FindByUuid(uuid string) *model.Peer {
	p := &model.Peer{}
	DB.Where("uuid = ?", uuid).First(p)
	return p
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

// AssignUser assigns an existing peer to an account under the quota lock. It
// charges only the slots the assignment actually adds (see
// PeerQuotaDeltaNames): binding a device that already counts as managed
// through its device group consumes no second managed-devices slot, while a
// first account assignment is still charged to assignments.
func (ps *PeerService) AssignUser(peer *model.Peer, userId uint) error {
	if peer == nil || peer.RowId == 0 {
		return errors.New("invalid peer")
	}
	if peer.UserId == userId {
		return nil
	}
	return license().WithQuotas(PeerQuotaDeltaNames(peer, userId, peer.GroupId), func() error {
		return DB.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).Update("user_id", userId).Error
	})
}

// UuidBindUserId binds a device to the account that just signed in. It is
// post-login bookkeeping, never a login gate: when the assignment would cross
// a quota the binding is skipped (and logged) while the login itself succeeds.
func (ps *PeerService) UuidBindUserId(deviceId string, uuid string, userId uint) {
	peer := ps.FindByUuid(uuid)
	if peer.RowId == 0 || peer.UserId == userId {
		return
	}
	if err := ps.AssignUser(peer, userId); err != nil {
		if Logger != nil {
			Logger.Warnf("device assignment was not applied: %v", err)
		}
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
	res.SetRequest(page, pageSize)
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

// Create inserts a peer row, enforcing the quotas the row consumes (see
// PeerQuotaNames). An unmanaged row consumes none.
func (ps *PeerService) Create(u *model.Peer) error {
	return license().WithQuotas(PeerQuotaNames(u.UserId, u.GroupId), func() error {
		return DB.Create(u).Error
	})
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
	// Only a device that becomes managed for the first time consumes quota;
	// renaming or regrouping an already managed device never does.
	var names []string
	if u.GroupId > 0 {
		var current model.Peer
		if err := DB.Select("user_id", "group_id").First(&current, u.RowId).Error; err != nil {
			return err
		}
		if current.UserId == 0 && current.GroupId == 0 {
			names = PeerQuotaNames(0, u.GroupId)
		}
	}
	return license().WithQuotas(names, func() error {
		return DB.Model(&model.Peer{}).Where("row_id = ?", u.RowId).Updates(changes).Error
	})
}
