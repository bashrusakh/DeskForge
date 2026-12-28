package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// AccessService decides whether one operator may open one device
// registration. The policy matrix itself is model.EvaluateAccess; this
// service only loads its inputs from the database.
type AccessService struct {
	// MustLogin is the HBBS MUST_LOGIN reader used by policy initialization
	// and the pre-activation report. It is nil in production, where the local
	// loopback command client is used; tests inject a fake.
	MustLogin MustLoginReader
}

// mustLoginReader returns the injected reader or the local HBBS command
// client. The AccessService itself may be a nil embedded pointer, so the
// receiver is checked before its field is read.
func (as *AccessService) mustLoginReader() MustLoginReader {
	if as != nil && as.MustLogin != nil {
		return as.MustLogin
	}
	return &ServerCmdService{}
}

// DecideForRegistration returns the ACL decision for the registration GUID
// guid. operatorId identifies the authenticated requester and is reloaded from
// the database, so a stale or blocked caller-supplied account is never
// authorized; it is ignored when anonymous is true. route names the connection
// path for later path-specific rules: the current matrix is route-independent
// and the value never changes a decision. switchCode is the presented switch
// code (empty for none): a live grant only feeds the SwitchBypass rule.
func (as *AccessService) DecideForRegistration(guid string, operatorId uint, anonymous bool, route model.AccessRoute, switchCode string) (model.AccessDecision, error) {
	return DecideRegistrationAccess(DB, guid, operatorId, anonymous, route, switchCode)
}

// DecideRegistrationAccess loads the requester, one registration projection
// and its policy inputs and evaluates the A06 matrix.
//
//   - The requester is validated first: operatorId is reloaded from the
//     database, a missing account denies with operator_missing and a
//     non-enabled account denies with operator_disabled. anonymous skips the
//     reload and has no identity at all.
//   - No row for the GUID denies with registration_missing; a quarantined or
//     registration_gone row denies with its own reason before any assignment,
//     user or grant is read, so a stale assignment is never a permission.
//   - An unreconciled row is not a matched registration and denies with
//     target_invalid.
//   - A registration whose HBBS status projection is unknown (NULL marker or
//     zero confirmation instant) denies with target_status_unknown: a fresh
//     registration has a known status from its HBBS read, so only
//     never-confirmed rows are affected and unknown is never read as enabled.
//   - The assigned user is loaded only for a verified owner: a legacy
//     unverified owner is not a permission and is denied by the matrix.
//   - The singleton policy is read for a device with no owner, no assignment
//     state and no device group, and whenever a switch grant was presented (its
//     SwitchBypass flag may widen a pure permission denial); a row whose id is
//     not model.AccessPolicyID is ignored, and an absent row keeps the mode
//     uninitialized, which the matrix treats as fail-closed.
//   - User group rules are read only for a verified owner's exact directional pair;
//     device group grants only when the device carries a device group.
//   - The narrow global-staff own-device exception loads the lowest-id default
//     organization id only for a verified global-staff owner whose device has a
//     nonzero-organization device group; it never widens group ACL paths.
//
// A database error returns a deny decision with evaluation_error plus the
// error, so a caller that ignores the decision still fails closed.
func DecideRegistrationAccess(db *gorm.DB, guid string, operatorId uint, anonymous bool, route model.AccessRoute, switchCode string) (model.AccessDecision, error) {
	if db == nil {
		return accessDecisionError(errors.New("access decision: no database"))
	}
	orgIsolation := organizationsFeatureEnabled()
	accessSubject := model.AccessSubject{
		Anonymous:        anonymous,
		SwitchAuthorized: switchGrantAuthorized(switchCode, switchNow()),
	}
	if !anonymous {
		var operator model.User
		err := db.Select("id", "group_id", "role", "status", "organization_id", "org_role").
			Where("id = ?", operatorId).First(&operator).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.AccessDecision{Reason: model.AccessReasonOperatorMissing}, nil
		}
		if err != nil {
			return accessDecisionError(fmt.Errorf("access decision: load operator: %w", err))
		}
		if operator.Status != model.COMMON_STATUS_ENABLE {
			return model.AccessDecision{Reason: model.AccessReasonOperatorDisabled}, nil
		}
		accessSubject.UserId = operator.Id
		accessSubject.GroupId = operator.GroupId
		accessSubject.IsAdmin = operator.Role.IsAdmin()
		if orgIsolation {
			accessSubject.IsGlobalStaff = isGlobalStaffRole(effectiveUserRole(&operator))
			subjectOrg, err := orgMembershipOrgID(db, &operator)
			if err != nil {
				return accessDecisionError(fmt.Errorf("access decision: load operator organization: %w", err))
			}
			accessSubject.OrganizationId = subjectOrg
			if operator.GroupId != 0 {
				groupOrg, err := groupOrganizationID(db, operator.GroupId)
				if err != nil {
					return accessDecisionError(fmt.Errorf("access decision: load operator group organization: %w", err))
				}
				accessSubject.GroupOrganizationId = groupOrg
			}
		}
	}

	var peer model.Peer
	err := db.Select(
		"row_id", "match_state", "hbbs_status", "hbbs_status_at",
		"user_id", "group_id", "assignment_state",
	).Where("guid = ?", guid).First(&peer).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.AccessDecision{Reason: model.AccessReasonRegistrationMissing}, nil
	}
	if err != nil {
		return accessDecisionError(fmt.Errorf("access decision: load registration: %w", err))
	}
	switch peer.MatchState {
	case model.PeerMatchStateMatched:
	case model.PeerMatchStateQuarantined:
		return model.AccessDecision{Reason: model.AccessReasonRegistrationQuarantined}, nil
	case model.PeerMatchStateRegistrationGone:
		return model.AccessDecision{Reason: model.AccessReasonRegistrationGone}, nil
	default:
		return model.AccessDecision{Reason: model.AccessReasonTargetInvalid}, nil
	}
	if !peer.HbbsStatusKnown() {
		return model.AccessDecision{Reason: model.AccessReasonTargetStatusUnknown}, nil
	}

	target := model.AccessTarget{
		Matched:         true,
		Disabled:        *peer.HbbsStatus != 0,
		AssignedUserId:  peer.UserId,
		AssignedGroupId: peer.GroupId,
		AssignmentState: peer.AssignmentState,
	}
	assigned := peer.UserId > 0 && peer.AssignmentState == model.PeerAssignmentStateVerified
	if assigned {
		var owner model.User
		err := db.Select("id", "group_id", "status", "role", "organization_id", "org_role").
			Where("id = ?", peer.UserId).First(&owner).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// A verified assignment whose account no longer exists is not a
			// permission.
			target.AssignedUserBlocked = true
		} else if err != nil {
			return accessDecisionError(fmt.Errorf("access decision: load assigned user: %w", err))
		} else {
			target.AssignedUserGroupId = owner.GroupId
			target.AssignedUserBlocked = owner.Status != model.COMMON_STATUS_ENABLE
			if orgIsolation {
				ownerOrg, err := orgMembershipOrgID(db, &owner)
				if err != nil {
					return accessDecisionError(fmt.Errorf("access decision: load assigned user organization: %w", err))
				}
				target.OwnerOrganizationId = ownerOrg
				ownerGroupOrg, err := groupOrganizationID(db, owner.GroupId)
				if err != nil {
					return accessDecisionError(fmt.Errorf("access decision: load assigned user group organization: %w", err))
				}
				target.OwnerGroupOrganizationId = ownerGroupOrg
				if isGlobalStaffRole(effectiveUserRole(&owner)) {
					target.AssignedUserGlobalStaff = true
					target.OrganizationId = 0
				} else {
					target.OrganizationId = ownerOrg
				}
			}
		}
	}
	var defaultOrgID uint
	if orgIsolation && peer.GroupId > 0 {
		var deviceGroup model.DeviceGroup
		err := scopeSubqueryDB(db).Select("id", "organization_id").First(&deviceGroup, peer.GroupId).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return accessDecisionError(fmt.Errorf("access decision: load device group organization: %w", err))
		}
		if err == nil {
			target.DeviceGroupOrganizationId = deviceGroup.OrganizationId
			target.DeviceGroupOrganizationKnown = true
			if target.AssignedUserGlobalStaff && deviceGroup.OrganizationId != 0 {
				defaultOrgID, err = defaultOrganizationID(db)
				if err != nil {
					return accessDecisionError(fmt.Errorf("access decision: load default organization: %w", err))
				}
			}
			if !assigned {
				target.OrganizationId = deviceGroup.OrganizationId
			}
		}
	}

	var policy model.AccessPolicy
	if (peer.UserId == 0 && peer.GroupId == 0 && peer.AssignmentState == model.PeerAssignmentStateNone) ||
		accessSubject.SwitchAuthorized {
		err := db.Select("id", "unassigned", "switch_bypass").Where("id = ?", model.AccessPolicyID).First(&policy).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return accessDecisionError(fmt.Errorf("access decision: load access policy: %w", err))
		}
	}
	var userRules []model.UserGroupRule
	if assigned && !accessSubject.Anonymous && accessSubject.GroupId != 0 && target.AssignedUserGroupId != 0 {
		if orgIsolation {
			if accessSubject.OrganizationId != 0 &&
				target.OrganizationId == accessSubject.OrganizationId &&
				accessSubject.GroupOrganizationId == accessSubject.OrganizationId &&
				target.OwnerGroupOrganizationId == accessSubject.OrganizationId {
				if err := db.Select("from_group_id", "to_group_id").
					Where("from_group_id = ? AND to_group_id = ? AND from_group_id IN (?) AND to_group_id IN (?)",
						accessSubject.GroupId, target.AssignedUserGroupId,
						orgGroupIDSubquery(db, accessSubject.OrganizationId),
						orgGroupIDSubquery(db, accessSubject.OrganizationId)).
					Find(&userRules).Error; err != nil {
					return accessDecisionError(fmt.Errorf("access decision: load user group rules: %w", err))
				}
			}
		} else if err := db.Select("from_group_id", "to_group_id").
			Where("from_group_id = ? AND to_group_id = ?", accessSubject.GroupId, target.AssignedUserGroupId).
			Find(&userRules).Error; err != nil {
			return accessDecisionError(fmt.Errorf("access decision: load user group rules: %w", err))
		}
	}
	var grants []model.DeviceGroupGrant
	if peer.GroupId > 0 {
		if err := db.Select("device_group_id", "grantee_type", "grantee_id").
			Where("device_group_id = ?", peer.GroupId).Find(&grants).Error; err != nil {
			return accessDecisionError(fmt.Errorf("access decision: load device group grants: %w", err))
		}
		if orgIsolation {
			filtered, err := filterDeviceGroupGrantsForOrg(db, grants, target.OrganizationId, target.DeviceGroupOrganizationId, accessSubject.OrganizationId)
			if err != nil {
				return accessDecisionError(fmt.Errorf("access decision: validate device group grants: %w", err))
			}
			grants = filtered
		}
	}
	rules := model.NewAccessRules(policy, userRules, grants)
	if orgIsolation {
		rules.OrganizationIsolation = true
		rules.DefaultOrganizationId = defaultOrgID
	}
	return model.EvaluateAccess(accessSubject, target, rules), nil
}

func filterDeviceGroupGrantsForOrg(db *gorm.DB, grants []model.DeviceGroupGrant, targetOrg, deviceGroupOrg, subjectOrg uint) ([]model.DeviceGroupGrant, error) {
	if targetOrg == 0 || targetOrg != subjectOrg || deviceGroupOrg != targetOrg {
		return nil, nil
	}
	validUsers := make(map[uint]bool)
	validGroups := make(map[uint]bool)
	filtered := make([]model.DeviceGroupGrant, 0, len(grants))
	for _, grant := range grants {
		switch grant.GranteeType {
		case model.GranteeTypeUser:
			valid, ok := validUsers[grant.GranteeId]
			if !ok {
				var user model.User
				err := scopeSubqueryDB(db).Select("id", "role", "organization_id", "org_role").
					First(&user, grant.GranteeId).Error
				if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					return nil, err
				}
				valid = err == nil && orgMemberInOrg(&user, targetOrg)
				validUsers[grant.GranteeId] = valid
			}
			if valid {
				filtered = append(filtered, grant)
			}
		case model.GranteeTypeGroup:
			valid, ok := validGroups[grant.GranteeId]
			if !ok {
				var group model.Group
				err := scopeSubqueryDB(db).Select("id", "organization_id").
					First(&group, grant.GranteeId).Error
				if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					return nil, err
				}
				valid = err == nil && group.OrganizationId == targetOrg
				validGroups[grant.GranteeId] = valid
			}
			if valid {
				filtered = append(filtered, grant)
			}
		}
	}
	return filtered, nil
}

// accessDecisionError keeps the returned decision fail-closed when the
// evaluation could not be completed.
func accessDecisionError(err error) (model.AccessDecision, error) {
	return model.AccessDecision{Reason: model.AccessReasonEvaluationError}, err
}
