package service

import (
	"errors"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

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

// ListInScope pages user groups belonging to scope's enabled organization.
// Global and invalid scopes are rejected before any query runs; organization 0
// and foreign-organization groups never enter the result.
func (us *GroupService) ListInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.GroupList, error) {
	if err := scope.RequireOrg(); err != nil {
		return nil, err
	}
	if DB == nil {
		return nil, errors.New("group list: database is nil")
	}
	if _, err := loadEnabledOrganization(DB, scope.OrgId); err != nil {
		return nil, err
	}
	res := &model.GroupList{Groups: []*model.Group{}}
	res.SetRequest(page, pageSize)
	tx, err := ScopeQuery(DB.Model(&model.Group{}), scope)
	if err != nil {
		return nil, err
	}
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return nil, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Groups).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// Create creates a legacy organization-0 user group while organizations are
// disabled. With organizations enabled a group must be created through
// CreateInScope with a selected organization.
func (us *GroupService) Create(u *model.Group) error {
	if organizationsFeatureEnabled() {
		if u == nil {
			return gorm.ErrInvalidData
		}
		if u.OrganizationId == 0 {
			return ErrOrgSelectionRequired
		}
		return us.CreateInScope(GlobalScope(), u.OrganizationId, u)
	}
	return DB.Create(u).Error
}

// CreateInScope creates one user group in the selected organization while
// organizations are enabled. Global staff use the validated organization
// selected by the controller; the organization row is locked and re-checked
// enabled in the same transaction. Flag-off preserves the legacy org-0 create.
func (us *GroupService) CreateInScope(scope Scope, orgID uint, u *model.Group) error {
	if !organizationsFeatureEnabled() {
		return us.Create(u)
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if !scope.Global {
		orgID = scope.OrgId
	}
	if orgID == 0 {
		return ErrOrgSelectionRequired
	}
	if u == nil {
		return gorm.ErrInvalidData
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		if _, err := LockOrganizationForShare(tx, orgID); err != nil {
			return err
		}
		u.OrganizationId = orgID
		return tx.Create(u).Error
	})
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
	return us.deleteGroup(GlobalScope(), u.Id, u.OrganizationId, operator, organizationsFeatureEnabled())
}

// DeleteInScope deletes one user group inside scope while organizations are
// enabled. Foreign or absent rows return gorm.ErrRecordNotFound without any
// row change or success audit; the audit organization comes from the persisted
// target row.
func (us *GroupService) DeleteInScope(scope Scope, id uint, operator *model.User) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if id == 0 {
		return gorm.ErrRecordNotFound
	}
	if !organizationsFeatureEnabled() {
		u := us.InfoById(id)
		if u.Id == 0 {
			return gorm.ErrRecordNotFound
		}
		return us.deleteGroup(GlobalScope(), id, u.OrganizationId, operator, false)
	}
	return us.deleteGroup(scope, id, 0, operator, true)
}

func (us *GroupService) deleteGroup(scope Scope, id uint, orgHint uint, operator *model.User, flagOn bool) error {
	orgID := orgHint
	if flagOn {
		probeQuery := DB.Model(&model.Group{}).Where("id = ?", id)
		if !scope.Global {
			probeQuery = probeQuery.Where("organization_id = ?", scope.OrgId)
		}
		var probe model.Group
		if err := probeQuery.Limit(1).Find(&probe).Error; err != nil {
			return err
		}
		if probe.Id == 0 {
			return gorm.ErrRecordNotFound
		}
		orgID = probe.OrganizationId
	}
	var clearedUsers, removedRules, removedGrants int64
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		lockOrgID := orgID
		if !flagOn {
			var probe model.Group
			if err := tx.Model(&model.Group{}).Select("id", "organization_id").
				Where("id = ?", id).Limit(1).Find(&probe).Error; err != nil {
				return err
			}
			if probe.Id == 0 {
				lockOrgID = 0
			} else {
				lockOrgID = probe.OrganizationId
			}
		}
		if lockOrgID > 0 {
			if _, err := LockOrganizationForUpdate(tx, lockOrgID); err != nil &&
				(flagOn || !errors.Is(err, gorm.ErrRecordNotFound)) {
				return err
			}
		}
		var target model.Group
		if flagOn {
			locked := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
			scoped, err := ScopeQuery(locked, scope)
			if err != nil {
				return err
			}
			if err := scoped.Select("id", "organization_id").Where("id = ?", id).First(&target).Error; err != nil {
				return err
			}
			orgID = target.OrganizationId
		} else if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Select("id", "organization_id").Where("id = ?", id).First(&target).Error; err == nil {
			orgID = target.OrganizationId
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		res := tx.Model(&model.User{}).Where("group_id = ?", id).Update("group_id", 0)
		if res.Error != nil {
			return res.Error
		}
		clearedUsers = res.RowsAffected
		res = tx.Where("from_group_id = ? OR to_group_id = ?", id, id).
			Delete(&model.UserGroupRule{})
		if res.Error != nil {
			return res.Error
		}
		removedRules = res.RowsAffected
		res = tx.Where("grantee_type = ? AND grantee_id = ?", model.GranteeTypeGroup, id).
			Delete(&model.DeviceGroupGrant{})
		if res.Error != nil {
			return res.Error
		}
		removedGrants = res.RowsAffected
		if err := tx.Where("id = ?", id).Delete(&model.Group{}).Error; err != nil {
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
			ObjectId:       strconv.FormatUint(uint64(id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        context,
		})
	})
	if outcome.txErr == nil {
		return nil
	}
	if flagOn {
		switch {
		case errors.Is(outcome.closureErr, gorm.ErrRecordNotFound),
			errors.Is(outcome.closureErr, ErrOrgContextDenied),
			errors.Is(outcome.closureErr, ErrScopeInvalid),
			errors.Is(outcome.closureErr, ErrOrgScopeRequired):
			return outcome.closureErr
		}
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionAccessGroupDelete,
			ObjectId:       strconv.FormatUint(uint64(id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), rowRollbackVerified(&model.Group{}, id),
	))
	return outcome.txErr
}

// Update writes the legacy full struct update while organizations are
// disabled. With organizations enabled only UpdateInScope's writable columns
// are used and organization_id is never changed.
func (us *GroupService) Update(u *model.Group) error {
	if organizationsFeatureEnabled() {
		return us.UpdateInScope(GlobalScope(), u)
	}
	return DB.Model(u).Updates(u).Error
}

// UpdateInScope updates only the writable name and type columns of one user
// group inside scope while organizations are enabled. Foreign or absent rows
// return gorm.ErrRecordNotFound; the organization id is never writable.
func (us *GroupService) UpdateInScope(scope Scope, u *model.Group) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u == nil || u.Id == 0 {
		return gorm.ErrRecordNotFound
	}
	if !organizationsFeatureEnabled() {
		return us.Update(u)
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var current model.Group
		locked := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
		scoped, err := ScopeQuery(locked, scope)
		if err != nil {
			return err
		}
		if err := scoped.Select("id").Where("id = ?", u.Id).First(&current).Error; err != nil {
			return err
		}
		updates := map[string]any{"name": u.Name}
		if u.Type != 0 {
			updates["type"] = u.Type
		}
		return tx.Model(&model.Group{}).Where("id = ?", current.Id).Updates(updates).Error
	})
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
	return us.deviceGroupDelete(GlobalScope(), u.Id, u.OrganizationId, operator, organizationsFeatureEnabled())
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
