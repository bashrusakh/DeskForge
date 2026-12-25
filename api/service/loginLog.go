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
// database failure from an empty login history.
func (us *LoginLogService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.LoginLogList, error) {
	res := &model.LoginLogList{LoginLogs: []*model.LoginLog{}}
	res.SetRequest(page, pageSize)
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

// ListCheckedInScope pages login logs inside scope. Organization scope filters
// organization_id to its own organization; global scope keeps the legacy list.
func (us *LoginLogService) ListCheckedInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.LoginLogList, error) {
	res := &model.LoginLogList{LoginLogs: []*model.LoginLog{}}
	res.SetRequest(page, pageSize)
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return res, err
	}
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

// InfoByIdInScope loads one login log inside scope. A foreign or absent id
// returns gorm.ErrRecordNotFound.
func (us *LoginLogService) InfoByIdInScope(scope Scope, id uint) (*model.LoginLog, error) {
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return nil, err
	}
	row := &model.LoginLog{}
	if err := FirstInScope(DB.Model(&model.LoginLog{}), scope, row, "id = ?", id); err != nil {
		return nil, err
	}
	return row, nil
}

// DeleteInScope removes one login log inside scope. A foreign or absent id
// returns gorm.ErrRecordNotFound without deleting anything.
func (us *LoginLogService) DeleteInScope(scope Scope, id uint) error {
	return deleteModelInScope(DB, scope, &model.LoginLog{}, id)
}

// BatchDeleteInScope removes the whole batch inside scope and rejects a mixed
// or missing batch as a whole without deleting anything.
func (us *LoginLogService) BatchDeleteInScope(scope Scope, ids []uint) error {
	return batchDeleteModelsInScope[model.LoginLog](DB, scope, ids)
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
