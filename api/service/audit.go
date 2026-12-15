package service

import (
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

type AuditService struct {
}

func (as *AuditService) AuditConnList(page, pageSize uint, where func(tx *gorm.DB)) *model.AuditConnList {
	res, _ := as.AuditConnListChecked(page, pageSize, where)
	return res
}

// AuditConnListChecked reports database failures to the history UI.
func (as *AuditService) AuditConnListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditConnList, error) {
	res := &model.AuditConnList{AuditConns: []*model.AuditConn{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.AuditConn{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.AuditConns).Error; err != nil {
		return res, err
	}
	return res, nil
}

// Create
func (as *AuditService) CreateAuditConn(u *model.AuditConn) error {
	res := DB.Create(u).Error
	return res
}
func (as *AuditService) DeleteAuditConn(u *model.AuditConn) error {
	return DB.Delete(u).Error
}

// Update
func (as *AuditService) UpdateAuditConn(u *model.AuditConn) error {
	return DB.Model(u).Updates(u).Error
}

// InfoByPeerIdAndConnId
func (as *AuditService) InfoByPeerIdAndConnId(peerId string, connId int64) (res *model.AuditConn) {
	res = &model.AuditConn{}
	DB.Where("peer_id = ? and conn_id = ?", peerId, connId).First(res)
	return
}

// InfoByPeerIdConnIdAndUuid scopes a stored audit row by the uuid recorded
// on it, so conn update/close writes cannot touch rows bound to another
// uuid. A missing row reports gorm.ErrRecordNotFound.
func (as *AuditService) InfoByPeerIdConnIdAndUuid(peerId string, connId int64, uuid string) (*model.AuditConn, error) {
	res := &model.AuditConn{}
	if err := DB.Where("peer_id = ? AND conn_id = ? AND uuid = ?", peerId, connId, uuid).First(res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ConnInfoById
func (as *AuditService) ConnInfoById(id uint) (res *model.AuditConn) {
	res = &model.AuditConn{}
	DB.Where("id = ?", id).First(res)
	return
}

// FileInfoById
func (as *AuditService) FileInfoById(id uint) (res *model.AuditFile) {
	res = &model.AuditFile{}
	DB.Where("id = ?", id).First(res)
	return
}

func (as *AuditService) AuditFileList(page, pageSize uint, where func(tx *gorm.DB)) *model.AuditFileList {
	res, _ := as.AuditFileListChecked(page, pageSize, where)
	return res
}

// AuditFileListChecked reports database failures to the history UI.
func (as *AuditService) AuditFileListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditFileList, error) {
	res := &model.AuditFileList{AuditFiles: []*model.AuditFile{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.AuditFile{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.AuditFiles).Error; err != nil {
		return res, err
	}
	return res, nil
}

// CreateAuditFile
func (as *AuditService) CreateAuditFile(u *model.AuditFile) error {
	res := DB.Create(u).Error
	return res
}
func (as *AuditService) DeleteAuditFile(u *model.AuditFile) error {
	return DB.Delete(u).Error
}

// Update
func (as *AuditService) UpdateAuditFile(u *model.AuditFile) error {
	return DB.Model(u).Updates(u).Error
}

func (as *AuditService) BatchDeleteAuditConn(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.AuditConn{}).Error
}

func (as *AuditService) BatchDeleteAuditFile(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.AuditFile{}).Error
}
