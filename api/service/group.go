package service

import (
	"errors"
	"strconv"

	"gorm.io/gorm"
	"rustdesk-server/api/model"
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
	res.SetRequest(page, pageSize)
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
// One access_group_delete audit entry records the operator and the affected row
// counts in the same transaction, so a failed audit write rolls the deletion
// back.
func (us *GroupService) Delete(u *model.Group, operator *model.User) error {
	if u == nil || u.Id == 0 {
		return errors.New("invalid group")
	}
	orgID := u.OrganizationId
	var clearedUsers, removedRules, removedGrants int64
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		var target model.Group
		if err := tx.Select("id", "organization_id").Where("id = ?", u.Id).First(&target).Error; err == nil {
			orgID = target.OrganizationId
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		res := tx.Model(&model.User{}).Where("group_id = ?", u.Id).Update("group_id", 0)
		if res.Error != nil {
			return res.Error
		}
		clearedUsers = res.RowsAffected
		res = tx.Where("from_group_id = ? OR to_group_id = ?", u.Id, u.Id).
			Delete(&model.UserGroupRule{})
		if res.Error != nil {
			return res.Error
		}
		removedRules = res.RowsAffected
		res = tx.Where("grantee_type = ? AND grantee_id = ?", model.GranteeTypeGroup, u.Id).
			Delete(&model.DeviceGroupGrant{})
		if res.Error != nil {
			return res.Error
		}
		removedGrants = res.RowsAffected
		if err := tx.Delete(u).Error; err != nil {
			return err
		}
		var context ServerAuditContext
		context.Count("cleared_users", clearedUsers)
		context.Count("removed_rules", removedRules)
		context.Count("removed_grants", removedGrants)
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionAccessGroupDelete,
			ObjectId:       strconv.FormatUint(uint64(u.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        context,
		})
	})
	if outcome.txErr == nil {
		return nil
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionAccessGroupDelete,
			ObjectId:       strconv.FormatUint(uint64(u.Id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), rowRollbackVerified(&model.Group{}, u.Id),
	))
	return outcome.txErr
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

// DeviceGroupListChecked distinguishes database errors from an empty directory.
func (us *GroupService) DeviceGroupListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.DeviceGroupList, error) {
	res := &model.DeviceGroupList{DeviceGroups: []*model.DeviceGroup{}}
	res.SetRequest(page, pageSize)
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
// access again and would otherwise stay dangling. One device_group_delete audit
// entry records the operator and the affected row counts in the same
// transaction, so a failed audit write rolls the deletion back.
func (us *GroupService) DeviceGroupDelete(u *model.DeviceGroup, operator *model.User) error {
	if u == nil || u.Id == 0 {
		return errors.New("invalid device group")
	}
	orgID := u.OrganizationId
	var clearedPeers, removedGrants int64
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		var target model.DeviceGroup
		if err := tx.Select("id", "organization_id").Where("id = ?", u.Id).First(&target).Error; err == nil {
			orgID = target.OrganizationId
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		res := tx.Model(&model.Peer{}).Where("group_id = ?", u.Id).Update("group_id", 0)
		if res.Error != nil {
			return res.Error
		}
		clearedPeers = res.RowsAffected
		res = tx.Where("device_group_id = ?", u.Id).Delete(&model.DeviceGroupGrant{})
		if res.Error != nil {
			return res.Error
		}
		removedGrants = res.RowsAffected
		if err := tx.Delete(u).Error; err != nil {
			return err
		}
		var context ServerAuditContext
		context.Count("cleared_peers", clearedPeers)
		context.Count("removed_grants", removedGrants)
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupDelete,
			ObjectId:       strconv.FormatUint(uint64(u.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        context,
		})
	})
	if outcome.txErr == nil {
		return nil
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupDelete,
			ObjectId:       strconv.FormatUint(uint64(u.Id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), rowRollbackVerified(&model.DeviceGroup{}, u.Id),
	))
	return outcome.txErr
}

// rowRollbackVerified reports whether the deleted row is still present after a
// failed transaction: a present row proves the delete did not commit, while an
// absent row is ambiguous.
func rowRollbackVerified(table interface{}, id uint) bool {
	var count int64
	if err := DB.Model(table).Where("id = ?", id).Count(&count).Error; err != nil {
		return false
	}
	return count > 0
}

func (us *GroupService) DeviceGroupUpdate(u *model.DeviceGroup) error {
	return DB.Model(u).Updates(u).Error
}
