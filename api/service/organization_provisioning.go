package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// DefaultOrgUserProvisionInput describes a self-service member created by a
// non-admin provisioning path (register, OAuth or LDAP) while organization
// administration is enabled.
type DefaultOrgUserProvisionInput struct {
	Username          string
	Email             string
	Nickname          string
	Avatar            string
	Remark            string
	Password          string
	Status            model.StatusCode
	EmailLinkEligible bool
	AfterCreate       func(tx *gorm.DB, user *model.User) error
}

// ProvisionDefaultOrgUser creates a self-service org_member in the
// lowest-id (default) organization. It follows the mutation lock order:
// global guard (when an enforced global quota is checked), default
// organization UPDATE lock, expiry gate, seat, global users quota, insert and
// optional dependent rows in one transaction.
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
	defaultOrg, err := defaultOrganization(db)
	if err != nil {
		return nil, fmt.Errorf("load default organization: %w", err)
	}
	var created *model.User
	for attempt := 0; attempt < 2; attempt++ {
		pre, err := effectiveEntitlementsForTx(db)
		if err != nil {
			return nil, err
		}
		needsGlobalGuard := pre.Enforced
		err = db.Transaction(func(tx *gorm.DB) error {
			if needsGlobalGuard {
				if err := LockMutationGuardGlobal(tx); err != nil {
					return err
				}
			}
			org, err := LockOrganizationForUpdate(tx, defaultOrg.Id)
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return fmt.Errorf("load default organization: %w", err)
				}
				return err
			}
			if org.Status != model.OrganizationStatusEnabled {
				return ErrOrganizationDisabled
			}
			ent, err := evaluateMutationEntitlementsTx(tx, true, needsGlobalGuard)
			if err != nil {
				return err
			}
			occupies := orgUserOccupiesSeat(model.RoleSelfService, model.OrgRoleMember, status)
			if err := checkOrgSeatCapacityTx(tx, org, false, occupies); err != nil {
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
			if err := applyIdentityForCreate(tx, user, input.EmailLinkEligible); err != nil {
				return err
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
		if errors.Is(err, errMutationGuardRetry) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return created, nil
	}
	return nil, errMutationGuardRetry
}
