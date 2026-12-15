package service

import (
	"errors"

	"rustdesk-server/api/model"
	"gorm.io/gorm"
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
