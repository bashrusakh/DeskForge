package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// DefaultOrgUserProvisionInput describes a self-service member created by a
// non-admin provisioning path (register, OAuth or LDAP) while organization
// administration is enabled.
type DefaultOrgUserProvisionInput struct {
	Username     string
	Email        string
	Nickname     string
	Avatar       string
	Remark       string
	Password     string
	Status       model.StatusCode
	BeforeCreate func(tx *gorm.DB) error
	AfterCreate  func(tx *gorm.DB, user *model.User) error
}

// ProvisionDefaultOrgUser creates a self-service org_member in the
// lowest-id (default) organization. It shares the organization mutation lock
// order: quota lock, transaction, default organization row lock, expiry,
// seat, global users quota, optional BeforeCreate hook, insert and optional
// dependent rows.
func ProvisionDefaultOrgUser(db *gorm.DB, input DefaultOrgUserProvisionInput) (*model.User, error) {
	if db == nil {
		return nil, errors.New("default organization provisioning: database is nil")
	}
	status := input.Status
	if status == 0 {
		status = model.COMMON_STATUS_ENABLE
	}
	if status != model.COMMON_STATUS_ENABLE && status != model.COMMON_STATUS_DISABLED {
		return nil, ErrOrgUserStatusInvalid
	}
	passwordHash := ""
	if input.Password != "" {
		if err := validateOrgPassword(input.Password); err != nil {
			return nil, err
		}
		var err error
		passwordHash, err = utils.EncryptPassword(input.Password)
		if err != nil {
			return nil, err
		}
	}
	var created *model.User
	err := license().WithQuotaLock(func(func(string, uint64) error) error {
		return db.Transaction(func(tx *gorm.DB) error {
			var org model.Organization
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("id asc").First(&org).Error; err != nil {
				return fmt.Errorf("load default organization: %w", err)
			}
			if org.Status != model.OrganizationStatusEnabled {
				return ErrOrganizationDisabled
			}
			ent, err := orgMutationEntitlements(tx)
			if err != nil {
				return err
			}
			occupies := orgUserOccupiesSeat(model.RoleSelfService, model.OrgRoleMember, status)
			if err := checkOrgSeatCapacityTx(tx, &org, false, occupies); err != nil {
				return err
			}
			if err := checkGlobalUsersQuotaTx(tx, ent, 1); err != nil {
				return err
			}
			groupID, err := DefaultGroupIdFor(tx, org.Id)
			if err != nil {
				return err
			}
			user := &model.User{
				Username:       input.Username,
				Email:          input.Email,
				Nickname:       input.Nickname,
				Avatar:         input.Avatar,
				Remark:         input.Remark,
				Password:       passwordHash,
				GroupId:        groupID,
				Role:           model.RoleSelfService,
				OrganizationId: org.Id,
				OrgRole:        model.OrgRoleMember,
				Status:         status,
			}
			if input.BeforeCreate != nil {
				if err := input.BeforeCreate(tx); err != nil {
					return err
				}
			}
			if err := tx.Create(user).Error; err != nil {
				return mapOrgUserDuplicateError(err)
			}
			if user.Id == 0 {
				return errors.New("default organization provisioning: missing generated id")
			}
			if input.AfterCreate != nil {
				if err := input.AfterCreate(tx, user); err != nil {
					return err
				}
			}
			created = user
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// provisionLegacyOrgUserByGroup creates a self-service organization member
// from the legacy admin create path when the organization flag is enabled. The
// selected group is authoritative for membership; caller-supplied organization
// and organization-role values are overwritten. The group is revalidated after
// the organization row lock inside the quota-locked transaction before expiry,
// seat, global users quota and insert.
func provisionLegacyOrgUserByGroup(db *gorm.DB, u *model.User) error {
	if db == nil {
		return errors.New("legacy organization user provisioning: database is nil")
	}
	if u.GroupId == 0 {
		return ErrOrgUserGroupInvalid
	}
	username, err := validateOrgUsername(u.Username)
	if err != nil {
		return err
	}
	status := u.Status
	if status == 0 {
		status = model.COMMON_STATUS_ENABLE
	}
	if status != model.COMMON_STATUS_ENABLE && status != model.COMMON_STATUS_DISABLED {
		return ErrOrgUserStatusInvalid
	}
	passwordHash := ""
	if u.Password != "" {
		if err := validateOrgPassword(u.Password); err != nil {
			return err
		}
		passwordHash, err = utils.EncryptPassword(u.Password)
		if err != nil {
			return err
		}
	}
	var created model.User
	err = license().WithQuotaLock(func(func(string, uint64) error) error {
		var group model.Group
		if err := db.First(&group, u.GroupId).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOrgUserGroupInvalid
			}
			return fmt.Errorf("load selected group: %w", err)
		}
		if group.OrganizationId == 0 {
			return ErrOrgUserGroupInvalid
		}
		return db.Transaction(func(tx *gorm.DB) error {
			var org model.Organization
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&org, group.OrganizationId).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrOrgUserGroupInvalid
				}
				return fmt.Errorf("load group organization: %w", err)
			}
			if org.Status != model.OrganizationStatusEnabled {
				return ErrOrganizationDisabled
			}
			groupID, err := resolveOrgUserGroup(tx, org.Id, group.Id, false)
			if err != nil {
				return err
			}
			if err := checkOrgUsernameAvailable(tx, username, 0); err != nil {
				return err
			}
			ent, err := orgMutationEntitlements(tx)
			if err != nil {
				return err
			}
			occupies := orgUserOccupiesSeat(model.RoleSelfService, model.OrgRoleMember, status)
			if err := checkOrgSeatCapacityTx(tx, &org, false, occupies); err != nil {
				return err
			}
			if err := checkGlobalUsersQuotaTx(tx, ent, 1); err != nil {
				return err
			}
			row := *u
			row.Id = 0
			row.Username = username
			row.Password = passwordHash
			row.GroupId = groupID
			row.Role = model.RoleSelfService
			row.OrganizationId = org.Id
			row.OrgRole = model.OrgRoleMember
			row.Status = status
			if err := tx.Create(&row).Error; err != nil {
				return mapOrgUserDuplicateError(err)
			}
			if row.Id == 0 {
				return errors.New("legacy organization user provisioning: missing generated id")
			}
			created = row
			return nil
		})
	})
	if err != nil {
		return err
	}
	*u = created
	return nil
}
