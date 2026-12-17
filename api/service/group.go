package service

import (
	"rustdesk-server/api/model"
	"gorm.io/gorm"
)

type GroupService struct {
}

// InfoById id
func (us *GroupService) InfoById(id uint) *model.Group {
	u := &model.Group{}
	DB.Where("id = ?", id).First(u)
	return u
}

// DefaultGroupId возвращает id системной группы по умолчанию (Type=GroupTypeDefault),
// в которую попадают новорегистрируемые пользователи. Раньше id=1 был зашит в коде
// — это ломается, если порядок создания групп иной. Фолбэк на 1
// сохраняет прежнее поведение, если группа почему-то не найдена.
func (us *GroupService) DefaultGroupId() uint {
	g := &model.Group{}
	if err := DB.Where("type = ?", model.GroupTypeDefault).Order("id asc").First(g).Error; err == nil && g.Id > 0 {
		return g.Id
	}
	return 1
}

func (us *GroupService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.GroupList, error) {
	res := &model.GroupList{Groups: []*model.Group{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.Group{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Groups).Error; err != nil {
		return res, err
	}
	return res, nil
}

// Create 
func (us *GroupService) Create(u *model.Group) error {
	res := DB.Create(u).Error
	return res
}
// Delete removes a Group and nulls out user.group_id references in a transaction.
// It also removes every directional user-group rule that names the group in
// either direction and every device-group grant that names it as the group
// grantee: neither could ever match a live member again.
// peer.group_id is NOT touched here: it stores DeviceGroup IDs, never Group IDs
// (the peer admin UI populates the group dropdown from /device_group/list).
// Peer–DeviceGroup cleanup is handled exclusively by DeviceGroupDelete.
func (us *GroupService) Delete(u *model.Group) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.User{}).Where("group_id = ?", u.Id).Update("group_id", 0).Error; err != nil {
			return err
		}
		if err := tx.Where("from_group_id = ? OR to_group_id = ?", u.Id, u.Id).
			Delete(&model.UserGroupRule{}).Error; err != nil {
			return err
		}
		if err := tx.Where("grantee_type = ? AND grantee_id = ?", model.GranteeTypeGroup, u.Id).
			Delete(&model.DeviceGroupGrant{}).Error; err != nil {
			return err
		}
		return tx.Delete(u).Error
	})
}

// Update 
func (us *GroupService) Update(u *model.Group) error {
	return DB.Model(u).Updates(u).Error
}

// DeviceGroupInfoById id
func (us *GroupService) DeviceGroupInfoById(id uint) *model.DeviceGroup {
	u := &model.DeviceGroup{}
	DB.Where("id = ?", id).First(u)
	return u
}

func (us *GroupService) DeviceGroupList(page, pageSize uint, where func(tx *gorm.DB)) *model.DeviceGroupList {
	res, _ := us.DeviceGroupListChecked(page, pageSize, where)
	return res
}

// DeviceGroupListChecked distinguishes database errors from an empty directory.
func (us *GroupService) DeviceGroupListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.DeviceGroupList, error) {
	res := &model.DeviceGroupList{DeviceGroups: []*model.DeviceGroup{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.DeviceGroup{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.DeviceGroups).Error; err != nil {
		return res, err
	}
	return res, nil
}

func (us *GroupService) DeviceGroupCreate(u *model.DeviceGroup) error {
	res := DB.Create(u).Error
	return res
}
// DeviceGroupDelete removes a DeviceGroup, nulls out peer.group_id references
// and removes its device-group grants in a transaction. peer.group_id stores
// DeviceGroup IDs (the peer admin UI populates the group dropdown from
// /device_group/list), so this is the correct and only place that clears
// peer–group assignments. A grant to a deleted device group could never grant
// access again and would otherwise stay dangling.
func (us *GroupService) DeviceGroupDelete(u *model.DeviceGroup) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Peer{}).Where("group_id = ?", u.Id).Update("group_id", 0).Error; err != nil {
			return err
		}
		if err := tx.Where("device_group_id = ?", u.Id).Delete(&model.DeviceGroupGrant{}).Error; err != nil {
			return err
		}
		return tx.Delete(u).Error
	})
}

func (us *GroupService) DeviceGroupUpdate(u *model.DeviceGroup) error {
	return DB.Model(u).Updates(u).Error
}
