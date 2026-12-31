package service

import (
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

type LoginLogService struct {
}

// InfoById id
func (us *LoginLogService) InfoById(id uint) *model.LoginLog {
	u := &model.LoginLog{}
	DB.Where("id = ?", id).First(u)
	return u
}

// ListChecked allows callers that display current state to distinguish a
// database failure from an empty login history. Global scope keeps the legacy
// unfiltered read; an organization scope reads only rows of that organization
// > 0, so organization-0 and foreign rows are invisible.
func (us *LoginLogService) ListChecked(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.LoginLogList, error) {
	res := &model.LoginLogList{LoginLogs: []*model.LoginLog{}}
	res.SetRequest(page, pageSize)
	tx, err := ScopeQuery(DB.Model(&model.LoginLog{}), scope)
	if err != nil {
		return res, err
	}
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

// Delete removes one login log row inside scope. Foreign and absent ids return
// the same gorm.ErrRecordNotFound.
func (us *LoginLogService) Delete(scope Scope, id uint) error {
	return deleteRowInScope[model.LoginLog](DB, scope, id)
}

// Update
func (us *LoginLogService) Update(u *model.LoginLog) error {
	return DB.Model(u).Updates(u).Error
}

func (us *LoginLogService) BatchDelete(scope Scope, ids []uint) error {
	return deleteRowsByIDsInScope[model.LoginLog](DB, scope, ids, organizationsFeatureEnabled())
}

func (us *LoginLogService) SoftDelete(l *model.LoginLog) error {
	l.IsDeleted = model.IsDeletedYes
	return us.Update(l)
}

func (us *LoginLogService) BatchSoftDelete(uid uint, ids []uint) error {
	return DB.Model(&model.LoginLog{}).Where("user_id = ? and id in (?)", uid, ids).Update("is_deleted", model.IsDeletedYes).Error
}
