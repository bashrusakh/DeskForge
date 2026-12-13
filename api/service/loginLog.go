package service

import (
	"rustdesk-server/api/model"
	"gorm.io/gorm"
)

type LoginLogService struct {
}

// InfoById id
func (us *LoginLogService) InfoById(id uint) *model.LoginLog {
	u := &model.LoginLog{}
	DB.Where("id = ?", id).First(u)
	return u
}

func (us *LoginLogService) List(page, pageSize uint, where func(tx *gorm.DB)) *model.LoginLogList {
	res, _ := us.ListChecked(page, pageSize, where)
	return res
}

// ListChecked allows callers that display current state to distinguish a
// database failure from an empty login history.
func (us *LoginLogService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.LoginLogList, error) {
	res := &model.LoginLogList{LoginLogs: []*model.LoginLog{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.LoginLog{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.LoginLogs).Error; err != nil {
		return res, err
	}
	return res, nil
}

// Create 
func (us *LoginLogService) Create(u *model.LoginLog) error {
	res := DB.Create(u).Error
	return res
}
func (us *LoginLogService) Delete(u *model.LoginLog) error {
	return DB.Delete(u).Error
}

// Update 
func (us *LoginLogService) Update(u *model.LoginLog) error {
	return DB.Model(u).Updates(u).Error
}

func (us *LoginLogService) BatchDelete(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.LoginLog{}).Error
}

func (us *LoginLogService) SoftDelete(l *model.LoginLog) error {
	l.IsDeleted = model.IsDeletedYes
	return us.Update(l)
}

func (us *LoginLogService) BatchSoftDelete(uid uint, ids []uint) error {
	return DB.Model(&model.LoginLog{}).Where("user_id = ? and id in (?)", uid, ids).Update("is_deleted", model.IsDeletedYes).Error
}
