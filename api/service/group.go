package service

import (
	"errors"
	"fmt"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/model"
)

type GroupService struct {
}

// InfoByIdChecked distinguishes an absent group from a database failure.
func (us *GroupService) InfoByIdChecked(id uint) (*model.Group, error) {
	if DB == nil {
		return nil, errors.New("load group: database is nil")
	}
	var u model.Group
	err := DB.Where("id = ?", id).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// InfoById id
func (us *GroupService) InfoById(id uint) *model.Group {
	u, err := us.InfoByIdChecked(id)
	if err != nil || u == nil {
		return &model.Group{}
	}
	return u
}

// DefaultGroupId returns the default group of the lowest-id organization for
// legacy callers. It returns 0 when the organization schema or default
// organization is unavailable in legacy fixtures and never falls back to
// group 1 or another organization's group.
func (us *GroupService) DefaultGroupId() uint {
	id, err := legacyDefaultGroupID(DB)
	if err != nil {
		return 0
	}
	return id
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

// ListCheckedInScope pages groups inside scope. Organization scope requires
// an enabled organization and never matches org-zero rows.
func (us *GroupService) ListCheckedInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.GroupList, error) {
	res := &model.GroupList{Groups: []*model.Group{}}
	res.SetRequest(page, pageSize)
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return res, err
	}
	tx, err := ScopeQuery(DB.Model(&model.Group{}), scope)
	if err != nil {
		return res, err
	}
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

// InfoByIdInScopeChecked loads one group inside scope. A foreign or missing row
// returns (nil, nil); scope and database failures are returned as errors.
func (us *GroupService) InfoByIdInScopeChecked(scope Scope, id uint) (*model.Group, error) {
	if DB == nil {
		return nil, fmt.Errorf("%w: database is nil", ErrScopeInvalid)
	}
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return nil, err
	}
	tx, err := ScopeQuery(scopeSubqueryDB(DB).Model(&model.Group{}), scope)
	if err != nil {
		return nil, err
	}
	var group model.Group
	err = tx.First(&group, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &group, nil
}

// InfoByIdInScope loads one group inside scope, returning a zero group for a
// foreign or missing row. Callers that must distinguish database failures use
// InfoByIdInScopeChecked.
func (us *GroupService) InfoByIdInScope(scope Scope, id uint) *model.Group {
	group, err := us.InfoByIdInScopeChecked(scope, id)
	if err != nil || group == nil {
		return &model.Group{}
	}
	return group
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
	var clearedUsers, removedRules, removedGrants int64
	auditOrgID := featureAuditOrganization(u.OrganizationId)
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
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
			OrganizationId: auditOrgID,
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
			OrganizationId: auditOrgID,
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

// DeviceGroupListCheckedInScope pages device groups inside scope.
func (us *GroupService) DeviceGroupListCheckedInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.DeviceGroupList, error) {
	res := &model.DeviceGroupList{DeviceGroups: []*model.DeviceGroup{}}
	res.SetRequest(page, pageSize)
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return res, err
	}
	tx, err := ScopeQuery(DB.Model(&model.DeviceGroup{}), scope)
	if err != nil {
		return res, err
	}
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
	var clearedPeers, removedGrants int64
	auditOrgID := featureAuditOrganization(u.OrganizationId)
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		// Read the current organization attribution, then lock the organization's
		// group range in id order before group or child writes. CLI resolution
		// takes the same organization index and primary-key order; flag-off
		// resolution scans the clustered primary key in id order, so no order inverts.
		var target model.DeviceGroup
		if err := tx.Select("id", "organization_id").Where("id = ?", u.Id).
			First(&target).Error; err != nil {
			return err
		}
		auditOrgID = featureAuditOrganization(target.OrganizationId)
		var ids []uint
		if err := tx.Model(&model.DeviceGroup{}).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("organization_id = ?", target.OrganizationId).
			Order("id ASC").
			Pluck("id", &ids).Error; err != nil {
			return err
		}
		found := false
		for _, id := range ids {
			if id == u.Id {
				found = true
				break
			}
		}
		if !found {
			return gorm.ErrRecordNotFound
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
			OrganizationId: auditOrgID,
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
			OrganizationId: auditOrgID,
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
