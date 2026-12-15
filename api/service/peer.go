package service

import (
	"errors"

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

// Delete removes only the API projection row. A device UUID is not an account
// identity, so this never revokes sessions; registration and device lifecycle
// belong to a later stage.
func (ps *PeerService) Delete(u *model.Peer) error {
	return DB.Delete(u).Error
}

// BatchDelete removes only the API projection rows; see Delete.
func (ps *PeerService) BatchDelete(ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	return DB.Where("row_id in (?)", ids).Delete(&model.Peer{}).Error
}

// RevokeUserDeviceSessions revokes only userId's sessions associated with the
// device row. The peer row itself is read, never changed.
func (ps *PeerService) RevokeUserDeviceSessions(rowId uint, userId uint) (int64, error) {
	return ps.RevokeUserDeviceSessionsBatch([]uint{rowId}, userId)
}

// RevokeUserDeviceSessionsBatch aggregates the caller's sessions for every
// requested device row and deletes exactly those token IDs in one transaction.
// Unknown rows revoke nothing. Matching compares UUID representations by bytes
// (normalizePeerUuid), so base64 and legacy hex device values agree.
func (ps *PeerService) RevokeUserDeviceSessionsBatch(rowIds []uint, userId uint) (int64, error) {
	if len(rowIds) == 0 || userId == 0 {
		return 0, nil
	}
	var revoked int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		var peers []model.Peer
		if err := tx.Select("row_id", "uuid").Where("row_id in (?)", rowIds).Find(&peers).Error; err != nil {
			return err
		}
		wanted := make(map[string]struct{}, len(peers))
		for _, peer := range peers {
			normalized, err := normalizePeerUuid(peer.Uuid)
			if err != nil || normalized == "" {
				continue
			}
			wanted[normalized] = struct{}{}
		}
		if len(wanted) == 0 {
			return nil
		}
		var tokens []model.UserToken
		if err := tx.Select("id", "device_uuid").Where("user_id = ?", userId).Find(&tokens).Error; err != nil {
			return err
		}
		var ids []uint
		for _, token := range tokens {
			normalized, err := normalizePeerUuid(token.DeviceUuid)
			if err != nil || normalized == "" {
				continue
			}
			if _, ok := wanted[normalized]; ok {
				ids = append(ids, token.Id)
			}
		}
		if len(ids) == 0 {
			return nil
		}
		res := tx.Where("user_id = ? AND id in (?)", userId, ids).Delete(&model.UserToken{})
		revoked = res.RowsAffected
		return res.Error
	})
	return revoked, err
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
