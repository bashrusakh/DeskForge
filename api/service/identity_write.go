package service

import (
	"errors"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

var (
	// ErrOrgUserEmailExists rejects an administrator write whose canonical
	// email already belongs to an eligible account in the same organization.
	ErrOrgUserEmailExists = errors.New("email already exists")
	// ErrEmailAlreadyInUse preserves the bounded self-service profile error.
	ErrEmailAlreadyInUse = errors.New("email already in use")
	// ErrLegacySelfServiceCreate rejects self-service accounts on the legacy
	// administrator create/register paths while organizations are enabled.
	ErrLegacySelfServiceCreate = errors.New("self-service accounts must be created with /api/admin/org/users/create")
	// ErrLegacyOrganizationCreate rejects organization assignment on the
	// legacy administrator create path.
	ErrLegacyOrganizationCreate = errors.New("legacy user create only creates global staff accounts")
	// ErrOauthLoginDenied is the bounded refusal shared by OAuth linking and
	// login failures so callers cannot distinguish email/account existence.
	ErrOauthLoginDenied = errors.New("OAuth sign-in failed")
	// errIdentityOrganizationChanged signals that a user's persisted
	// organization changed between the pre-read and the locked transaction.
	errIdentityOrganizationChanged = errors.New("identity organization changed")
)

// applyIdentityForCreate computes and attaches canonical identity columns to
// a new user row. On flag-on it rejects canonical username collisions across
// all organizations and eligible-email collisions within the user's
// organization; on flag-off it leaves a colliding username_key NULL so legacy
// uniqueness responses stay unchanged.
func applyIdentityForCreate(tx *gorm.DB, u *model.User, emailEligible bool) error {
	usernameKey, err := identityUsernameKeyForWrite(tx, u.Username, 0)
	if err != nil {
		return err
	}
	u.UsernameKey = usernameKey
	if emailEligible {
		u.EmailLinkEligible = true
		u.EmailKey = CanonicalIdentityKey(u.Email)
		if organizationsFeatureEnabled() {
			if err := checkOrgEmailKeyAvailableTx(tx, u.OrganizationId, u.Email, 0); err != nil {
				return err
			}
		}
	} else {
		u.EmailLinkEligible = false
		u.EmailKey = nil
	}
	return nil
}

// writeIdentityKeysTx updates canonical identity columns for an existing user
// in the caller's transaction. orgID is the destination organization whose
// eligible-email uniqueness the write must satisfy. A nil username leaves
// username_key untouched; non-nil username enforces flag-on canonical
// uniqueness. Email eligibility and key are always written together with the
// caller's profile update.
func writeIdentityKeysTx(tx *gorm.DB, current *model.User, orgID uint, username *string, email string, emailEligible bool) error {
	if current == nil || current.Id == 0 {
		return errors.New("invalid account")
	}
	updates := map[string]any{}
	if username != nil {
		usernameKey, err := identityUsernameKeyForWrite(tx, *username, current.Id)
		if err != nil {
			return err
		}
		if usernameKey == nil {
			updates["username_key"] = nil
		} else {
			updates["username_key"] = *usernameKey
		}
	}
	if emailEligible {
		if organizationsFeatureEnabled() {
			if err := checkOrgEmailKeyAvailableTx(tx, orgID, email, current.Id); err != nil {
				return err
			}
		}
		updates["email_link_eligible"] = true
		if emailKey := CanonicalIdentityKey(email); emailKey == nil {
			updates["email_key"] = nil
		} else {
			updates["email_key"] = *emailKey
		}
	} else {
		updates["email_link_eligible"] = false
		updates["email_key"] = nil
	}
	if len(updates) == 0 {
		return nil
	}
	return tx.Model(&model.User{}).Where("id = ?", current.Id).Updates(updates).Error
}

func identityUsernameKeyForWrite(tx *gorm.DB, username string, excludeID uint) (*string, error) {
	key := CanonicalIdentityKey(username)
	if key == nil {
		return nil, nil
	}
	var count int64
	query := tx.Model(&model.User{}).Where("username_key = ?", *key)
	if excludeID != 0 {
		query = query.Where("id <> ?", excludeID)
	}
	if err := query.Count(&count).Error; err != nil {
		return nil, err
	}
	if count > 0 {
		if organizationsFeatureEnabled() {
			return nil, ErrOrgUserUsernameExists
		}
		return nil, nil
	}
	if organizationsFeatureEnabled() {
		// Flag-on startup fails closed on NULL keys, but a canonical collision
		// group (all rows NULL after EnsureIdentityKeys) must also block new
		// writes instead of silently creating a third colliding account.
		var unkeyed []model.User
		unkeyedQuery := tx.Model(&model.User{}).
			Select("id", "username").
			Where("username_key IS NULL AND username <> ''")
		if excludeID != 0 {
			unkeyedQuery = unkeyedQuery.Where("id <> ?", excludeID)
		}
		if err := unkeyedQuery.Find(&unkeyed).Error; err != nil {
			return nil, err
		}
		for i := range unkeyed {
			if other := CanonicalIdentityKey(unkeyed[i].Username); other != nil && *other == *key {
				return nil, ErrOrgUserUsernameExists
			}
		}
	}
	return key, nil
}

// needsOrgZeroEligibleEmailGuard reports whether a flag-on write asserts an
// eligible canonical email in organization 0 and therefore must serialize on
// the global mutation guard row.
func needsOrgZeroEligibleEmailGuard(orgID uint, email string, emailEligible bool) bool {
	return organizationsFeatureEnabled() && emailEligible && orgID == 0 && CanonicalIdentityKey(email) != nil
}

func checkOrgEmailKeyAvailableTx(tx *gorm.DB, orgID uint, email string, excludeID uint) error {
	key := CanonicalIdentityKey(email)
	if key == nil {
		return nil
	}
	query := tx.Model(&model.User{}).
		Where("organization_id = ? AND email_key = ? AND email_link_eligible = ?", orgID, *key, true)
	if excludeID != 0 {
		query = query.Where("id <> ?", excludeID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrOrgUserEmailExists
	}
	return nil
}

func defaultOrganization(db *gorm.DB) (*model.Organization, error) {
	var org model.Organization
	if err := db.Order("id asc").First(&org).Error; err != nil {
		return nil, err
	}
	return &org, nil
}

func validateOauthLinkedUser(db *gorm.DB, userID uint) (*model.User, error) {
	if userID == 0 {
		return nil, ErrOauthLoginDenied
	}
	var user model.User
	if err := db.First(&user, userID).Error; err != nil {
		return nil, ErrOauthLoginDenied
	}
	defaultOrg, err := defaultOrganization(db)
	if err != nil {
		return nil, ErrOauthLoginDenied
	}
	if user.Status != model.COMMON_STATUS_ENABLE || user.Role != model.RoleSelfService ||
		!validOrganizationRole(user.OrgRole) || user.OrganizationId != defaultOrg.Id {
		return nil, ErrOauthLoginDenied
	}
	var org model.Organization
	if err := db.First(&org, defaultOrg.Id).Error; err != nil || org.Status != model.OrganizationStatusEnabled {
		return nil, ErrOauthLoginDenied
	}
	return &user, nil
}

func oauthEmailLinkCandidatesTx(tx *gorm.DB, orgID uint, emailKey *string) ([]model.User, error) {
	if emailKey == nil {
		return nil, nil
	}
	var users []model.User
	err := tx.Where(
		"organization_id = ? AND email_key = ? AND email_link_eligible = ? AND role = ? AND org_role IN ?",
		orgID, *emailKey, true, model.RoleSelfService,
		model.OrgRoles(),
	).Order("id asc").Limit(2).Find(&users).Error
	return users, err
}
