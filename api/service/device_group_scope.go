package service

import (
	"errors"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// errDeviceGroupOrganizationChanged signals that a device group's persisted
// organization changed between the pre-read and the locked transaction.
var errDeviceGroupOrganizationChanged = errors.New("device group organization changed")

// DeviceGroupInfoByIdInScope loads one device group inside scope. A foreign or
// absent id returns gorm.ErrRecordNotFound, indistinguishable to the caller.
func (us *GroupService) DeviceGroupInfoByIdInScope(scope Scope, id uint) (*model.DeviceGroup, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var group model.DeviceGroup
	if err := FirstInScope(DB, scope, &group, "id = ?", id); err != nil {
		return nil, err
	}
	return &group, nil
}

// DeviceGroupListInScope pages device groups restricted to scope's
// organization_id; the global scope keeps the legacy unfiltered listing.
func (us *GroupService) DeviceGroupListInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.DeviceGroupList, error) {
	res := &model.DeviceGroupList{DeviceGroups: []*model.DeviceGroup{}}
	res.SetRequest(page, pageSize)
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

// DeviceGroupCreateInScope creates one device group in the selected
// organization while organizations are enabled. An organization principal
// always targets its own organization; global staff use the validated
// organization selected by the controller. Under the organization SHARE lock
// the actor's persisted organization permission is revalidated and then the
// expiration gate is checked before the row is written. Flag-off preserves the
// legacy org-0 create.
func (us *GroupService) DeviceGroupCreateInScope(scope Scope, orgID uint, u *model.DeviceGroup, actor *model.User) error {
	if !organizationsFeatureEnabled() {
		return us.DeviceGroupCreate(u)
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
	return DB.Transaction(func(tx *gorm.DB) error {
		if _, err := LockOrganizationForShare(tx, orgID); err != nil {
			return err
		}
		if !scope.Global {
			if err := requireOrgActorPermissionTx(tx, actor, orgID, model.OrgPermissionGroupsManage); err != nil {
				return err
			}
		}
		if _, err := evaluateMutationEntitlementsTx(tx, false, false); err != nil {
			return err
		}
		u.OrganizationId = orgID
		return tx.Create(u).Error
	})
}

// DeviceGroupUpdateInScope updates only the display name of one device group
// inside scope. Foreign or absent rows return gorm.ErrRecordNotFound; the
// organization id is never writable. While organizations are enabled the
// target's organization is read first, locked and re-checked enabled before
// the actor's persisted permission and the target row lock, and the target
// organization is fenced unchanged.
func (us *GroupService) DeviceGroupUpdateInScope(scope Scope, u *model.DeviceGroup, actor *model.User) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u == nil || u.Id == 0 {
		return gorm.ErrRecordNotFound
	}
	if !organizationsFeatureEnabled() {
		return us.DeviceGroupUpdate(u)
	}
	var snapshot model.DeviceGroup
	scopedSnapshot, err := ScopeQuery(DB.Model(&model.DeviceGroup{}), scope)
	if err != nil {
		return err
	}
	if err := scopedSnapshot.Select("id", "organization_id").Where("id = ?", u.Id).First(&snapshot).Error; err != nil {
		return err
	}
	orgID := snapshot.OrganizationId
	for attempt := 0; attempt < 3; attempt++ {
		err = DB.Transaction(func(tx *gorm.DB) error {
			org, lockErr := LockOrganizationForUpdate(tx, orgID)
			if lockErr != nil {
				if errors.Is(lockErr, gorm.ErrRecordNotFound) {
					return gorm.ErrRecordNotFound
				}
				return lockErr
			}
			if org.Status != model.OrganizationStatusEnabled {
				return ErrOrganizationDisabled
			}
			if !scope.Global {
				if err := requireOrgActorPermissionTx(tx, actor, orgID, model.OrgPermissionGroupsManage); err != nil {
					return err
				}
			}
			var current model.DeviceGroup
			locked := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
			scoped, err := ScopeQuery(locked, scope)
			if err != nil {
				return err
			}
			if err := scoped.Select("id", "organization_id").Where("id = ?", u.Id).First(&current).Error; err != nil {
				return err
			}
			if current.OrganizationId != orgID {
				return errDeviceGroupOrganizationChanged
			}
			return tx.Model(&model.DeviceGroup{}).Where("id = ?", current.Id).
				Update("name", u.Name).Error
		})
		if errors.Is(err, errDeviceGroupOrganizationChanged) {
			var next model.DeviceGroup
			scopedSnapshot, err = ScopeQuery(DB.Model(&model.DeviceGroup{}), scope)
			if err != nil {
				return err
			}
			if err := scopedSnapshot.Select("id", "organization_id").Where("id = ?", u.Id).First(&next).Error; err != nil {
				return err
			}
			orgID = next.OrganizationId
			continue
		}
		return err
	}
	return errDeviceGroupOrganizationChanged
}

// DeviceGroupDeleteInScope deletes one device group inside scope. While
// organizations are enabled the transaction takes the organization UPDATE lock
// first (serializing with disable and with peer/CLI SHARE operations),
// revalidates the actor's persisted organization permission, loads the target
// inside scope, clears matching peers' group_id (own organization only for a
// tenant scope; all matching rows for global staff while preserving each
// peer's organization), removes device-group grants, deletes the group and
// writes the device_group_delete audit entry attributed to the group's
// organization.
func (us *GroupService) DeviceGroupDeleteInScope(scope Scope, id uint, operator *model.User) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if id == 0 {
		return gorm.ErrRecordNotFound
	}
	return us.deviceGroupDelete(scope, id, 0, operator, organizationsFeatureEnabled())
}

func (us *GroupService) deviceGroupDelete(scope Scope, id uint, orgHint uint, operator *model.User, flagOn bool) error {
	if !flagOn {
		return deviceGroupDeleteLegacy(id, orgHint, operator)
	}
	var probe model.DeviceGroup
	probeQuery := DB.Model(&model.DeviceGroup{}).Where("id = ?", id)
	if !scope.Global {
		probeQuery = probeQuery.Where("organization_id = ?", scope.OrgId)
	}
	if err := probeQuery.Limit(1).Find(&probe).Error; err != nil {
		return err
	}
	if probe.Id == 0 {
		return gorm.ErrRecordNotFound
	}
	orgID := probe.OrganizationId
	var clearedPeers, removedGrants int64
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		if orgID > 0 {
			org, err := LockOrganizationForUpdate(tx, orgID)
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return gorm.ErrRecordNotFound
				}
				return err
			}
			if org.Status != model.OrganizationStatusEnabled {
				return ErrOrganizationDisabled
			}
			if !scope.Global {
				if err := requireOrgActorPermissionTx(tx, operator, orgID, model.OrgPermissionGroupsManage); err != nil {
					return err
				}
			}
		}
		locked := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
		scoped, err := ScopeQuery(locked, scope)
		if err != nil {
			return err
		}
		var target model.DeviceGroup
		if err := scoped.Where("id = ?", id).First(&target).Error; err != nil {
			return err
		}
		orgID = target.OrganizationId
		peerQuery := tx.Model(&model.Peer{}).Where("group_id = ?", id)
		if !scope.Global {
			peerQuery = peerQuery.Where("organization_id = ?", scope.OrgId)
		}
		res := peerQuery.Update("group_id", 0)
		if res.Error != nil {
			return res.Error
		}
		clearedPeers = res.RowsAffected
		res = tx.Where("device_group_id = ?", id).Delete(&model.DeviceGroupGrant{})
		if res.Error != nil {
			return res.Error
		}
		removedGrants = res.RowsAffected
		if err := tx.Where("id = ?", id).Delete(&model.DeviceGroup{}).Error; err != nil {
			return err
		}
		var context ServerAuditContext
		context.Count("cleared_peers", clearedPeers)
		context.Count("removed_grants", removedGrants)
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupDelete,
			ObjectId:       strconv.FormatUint(uint64(id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        context,
		})
	})
	if outcome.txErr == nil {
		return nil
	}
	if errors.Is(outcome.closureErr, gorm.ErrRecordNotFound) ||
		errors.Is(outcome.closureErr, ErrOrganizationDisabled) ||
		errors.Is(outcome.closureErr, ErrOrgContextDenied) ||
		errors.Is(outcome.closureErr, ErrOrgPermissionDenied) ||
		errors.Is(outcome.closureErr, ErrScopeInvalid) {
		return outcome.closureErr
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupDelete,
			ObjectId:       strconv.FormatUint(uint64(id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), rowRollbackVerified(&model.DeviceGroup{}, id),
	))
	return outcome.txErr
}

// deviceGroupDeleteLegacy is the original flag-off delete: one audited
// transaction with the same row counts, context and failure entry.
func deviceGroupDeleteLegacy(id uint, orgHint uint, operator *model.User) error {
	orgID := orgHint
	var clearedPeers, removedGrants int64
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		var target model.DeviceGroup
		if err := tx.Select("id", "organization_id").Where("id = ?", id).First(&target).Error; err == nil {
			orgID = target.OrganizationId
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		res := tx.Model(&model.Peer{}).Where("group_id = ?", id).Update("group_id", 0)
		if res.Error != nil {
			return res.Error
		}
		clearedPeers = res.RowsAffected
		res = tx.Where("device_group_id = ?", id).Delete(&model.DeviceGroupGrant{})
		if res.Error != nil {
			return res.Error
		}
		removedGrants = res.RowsAffected
		if err := tx.Where("id = ?", id).Delete(&model.DeviceGroup{}).Error; err != nil {
			return err
		}
		var context ServerAuditContext
		context.Count("cleared_peers", clearedPeers)
		context.Count("removed_grants", removedGrants)
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupDelete,
			ObjectId:       strconv.FormatUint(uint64(id), 10),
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
			ObjectId:       strconv.FormatUint(uint64(id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), rowRollbackVerified(&model.DeviceGroup{}, id),
	))
	return outcome.txErr
}
