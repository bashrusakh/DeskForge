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
//   - With organizations enabled a tenant requester (self-service) must have a
//     valid org_role, organization_id > 0 and an existing enabled organization;
//     otherwise it fails closed with organization_mismatch. Global staff keep
//     the legacy matrix unchanged.
//   - No row for the GUID denies with registration_missing; a quarantined or
//     registration_gone row denies with its own reason before any assignment,
//     user or grant is read, so a stale assignment is never a permission.
//   - A tenant requester may target only a peer whose organization_id equals
//     its enabled organization (> 0); another organization, organization 0 or
//     a disabled organization denies with organization_mismatch before any
//     registration state is exposed. That barrier is never switch-bypassable.
//   - An unreconciled row is not a matched registration and denies with
//     target_invalid.
//   - A registration whose HBBS status projection is unknown (NULL marker or
//     zero confirmation instant) denies with target_status_unknown: a fresh
//     registration has a known status from its HBBS read, so only
//     never-confirmed rows are affected and unknown is never read as enabled.
//   - The assigned user is loaded only for a verified owner: a legacy
//     unverified owner is not a permission and is denied by the matrix. For a
//     tenant requester a verified owner must be a self-service account of the
//     same enabled organization; a missing owner remains assigned_user_blocked,
//     an owner outside the organization (including global staff) is
//     organization_mismatch, and a disabled same-organization owner stays
//     assigned_user_blocked.
//   - The singleton policy is read for a device with no owner, no assignment
//     state and no device group, and whenever a switch grant was presented (its
//     SwitchBypass flag may widen a pure permission denial); a row whose id is
//     not model.AccessPolicyID is ignored, and an absent row keeps the mode
//     uninitialized, which the matrix treats as fail-closed.
//   - User group rules are read only for a verified owner's exact directional
//     pair; device group grants only when the device carries a device group.
//     For a tenant requester both rule groups must belong to its organization,
//     and the device group plus every applied grantee must belong to that
//     organization and the grantee must not be global staff; cross-organization
//     or organization-0 rows stay stored but inert.
//
// A database error returns a deny decision with evaluation_error plus the
// error, so a caller that ignores the decision still fails closed.
func DecideRegistrationAccess(db *gorm.DB, guid string, operatorId uint, anonymous bool, route model.AccessRoute, switchCode string) (model.AccessDecision, error) {
	if db == nil {
		return accessDecisionError(errors.New("access decision: no database"))
	}
	flagOn := organizationsFeatureEnabled()
	organizationMismatch := model.AccessDecision{Reason: model.AccessReasonOrganizationMismatch}
	accessSubject := model.AccessSubject{
		Anonymous:        anonymous,
		SwitchAuthorized: switchGrantAuthorized(switchCode, switchNow()),
	}
	var tenantOrgID uint
	tenant := false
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
		if flagOn && !isGlobalStaffRole(operator.Role) {
			if operator.Role != model.RoleSelfService || operator.OrganizationId == 0 ||
				!validOrganizationRole(operator.OrgRole) {
				return organizationMismatch, nil
			}
			org, orgErr := enabledAccessOrganization(db, operator.OrganizationId)
			if orgErr != nil {
				return accessDecisionError(fmt.Errorf("access decision: load operator organization: %w", orgErr))
			}
			if org == nil {
				return organizationMismatch, nil
			}
			tenant = true
			tenantOrgID = org.Id
		}
	}

	var peer model.Peer
	err := db.Select(
		"row_id", "match_state", "hbbs_status", "hbbs_status_at",
		"user_id", "group_id", "assignment_state", "organization_id",
	).Where("guid = ?", guid).First(&peer).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.AccessDecision{Reason: model.AccessReasonRegistrationMissing}, nil
	}
	if err != nil {
		return accessDecisionError(fmt.Errorf("access decision: load registration: %w", err))
	}
	// A tenant target must be owned by the requester's enabled organization;
	// matching the organization also proves the target's organization is
	// enabled because tenantOrgID was loaded enabled above.
	if tenant && (peer.OrganizationId == 0 || peer.OrganizationId != tenantOrgID) {
		return organizationMismatch, nil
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
		err := db.Select("id", "group_id", "status", "role", "organization_id").
			Where("id = ?", peer.UserId).First(&owner).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// A verified assignment whose account no longer exists is not a
			// permission.
			target.AssignedUserBlocked = true
		} else if err != nil {
			return accessDecisionError(fmt.Errorf("access decision: load assigned user: %w", err))
		} else {
			if tenant && (owner.OrganizationId == 0 || owner.OrganizationId != tenantOrgID ||
				isGlobalStaffRole(effectiveUserRole(&owner))) {
				return organizationMismatch, nil
			}
			target.AssignedUserGroupId = owner.GroupId
			target.AssignedUserBlocked = owner.Status != model.COMMON_STATUS_ENABLE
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
		applyRules := true
		if tenant {
			allowed, groupErr := accessGroupsBelongToOrganization(
				db, tenantOrgID, accessSubject.GroupId, target.AssignedUserGroupId,
			)
			if groupErr != nil {
				return accessDecisionError(fmt.Errorf("access decision: load user groups: %w", groupErr))
			}
			applyRules = allowed
		}
		if applyRules {
			if err := db.Select("from_group_id", "to_group_id").
				Where("from_group_id = ? AND to_group_id = ?", accessSubject.GroupId, target.AssignedUserGroupId).
				Find(&userRules).Error; err != nil {
				return accessDecisionError(fmt.Errorf("access decision: load user group rules: %w", err))
			}
		}
	}
	var grants []model.DeviceGroupGrant
	if peer.GroupId > 0 {
		loadGrants := true
		if tenant {
			var deviceGroup model.DeviceGroup
			dgErr := db.Select("id", "organization_id").
				Where("id = ?", peer.GroupId).First(&deviceGroup).Error
			if errors.Is(dgErr, gorm.ErrRecordNotFound) {
				loadGrants = false
			} else if dgErr != nil {
				return accessDecisionError(fmt.Errorf("access decision: load device group: %w", dgErr))
			} else if deviceGroup.OrganizationId == 0 || deviceGroup.OrganizationId != tenantOrgID {
				loadGrants = false
			}
		}
		if loadGrants {
			if err := db.Select("device_group_id", "grantee_type", "grantee_id").
				Where("device_group_id = ?", peer.GroupId).Find(&grants).Error; err != nil {
				return accessDecisionError(fmt.Errorf("access decision: load device group grants: %w", err))
			}
			if tenant {
				filtered, filterErr := filterTenantDeviceGroupGrants(db, tenantOrgID, grants)
				if filterErr != nil {
					return accessDecisionError(fmt.Errorf("access decision: filter device group grants: %w", filterErr))
				}
				grants = filtered
			}
		}
	}
	return model.EvaluateAccess(accessSubject, target, model.NewAccessRules(policy, userRules, grants)), nil
}

// enabledAccessOrganization returns the organization when id addresses an
// existing enabled organization; a missing or disabled organization returns nil
// with no error so the caller can record the organization barrier denial.
func enabledAccessOrganization(db *gorm.DB, id uint) (*model.Organization, error) {
	if id == 0 {
		return nil, nil
	}
	var org model.Organization
	err := db.Select("id", "status").Where("id = ?", id).First(&org).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if org.Status != model.OrganizationStatusEnabled {
		return nil, nil
	}
	return &org, nil
}

// accessGroupsBelongToOrganization reports whether every distinct group id
// exists in organization orgID (> 0). Groups are read by primary key with the
// organization predicate, so no LIKE match or per-group query is used.
func accessGroupsBelongToOrganization(db *gorm.DB, orgID uint, groupIDs ...uint) (bool, error) {
	if orgID == 0 || len(groupIDs) == 0 {
		return false, nil
	}
	unique := make([]uint, 0, len(groupIDs))
	seen := make(map[uint]struct{}, len(groupIDs))
	for _, id := range groupIDs {
		if id == 0 {
			return false, nil
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	var count int64
	if err := db.Model(&model.Group{}).
		Where("id IN ? AND organization_id = ?", unique, orgID).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count == int64(len(unique)), nil
}

// filterTenantDeviceGroupGrants keeps only grants whose user or group grantee
// belongs to organization orgID (> 0); a global staff user is never a tenant
// grantee. Distinct grantees are resolved in one indexed lookup per type, never
// per grant.
func filterTenantDeviceGroupGrants(db *gorm.DB, orgID uint, grants []model.DeviceGroupGrant) ([]model.DeviceGroupGrant, error) {
	if orgID == 0 || len(grants) == 0 {
		return nil, nil
	}
	var userIds, groupIds []uint
	seenUsers := make(map[uint]struct{})
	seenGroups := make(map[uint]struct{})
	for _, grant := range grants {
		if grant.GranteeId == 0 {
			continue
		}
		switch grant.GranteeType {
		case model.GranteeTypeUser:
			if _, ok := seenUsers[grant.GranteeId]; !ok {
				seenUsers[grant.GranteeId] = struct{}{}
				userIds = append(userIds, grant.GranteeId)
			}
		case model.GranteeTypeGroup:
			if _, ok := seenGroups[grant.GranteeId]; !ok {
				seenGroups[grant.GranteeId] = struct{}{}
				groupIds = append(groupIds, grant.GranteeId)
			}
		}
	}
	allowedUsers := make(map[uint]bool, len(userIds))
	if len(userIds) > 0 {
		var users []model.User
		if err := db.Select("id", "organization_id", "role").
			Where("id IN ? AND organization_id = ?", userIds, orgID).Find(&users).Error; err != nil {
			return nil, err
		}
		for i := range users {
			if !isGlobalStaffRole(effectiveUserRole(&users[i])) {
				allowedUsers[users[i].Id] = true
			}
		}
	}
	allowedGroups := make(map[uint]bool, len(groupIds))
	if len(groupIds) > 0 {
		var groups []model.Group
		if err := db.Select("id", "organization_id").
			Where("id IN ? AND organization_id = ?", groupIds, orgID).Find(&groups).Error; err != nil {
			return nil, err
		}
		for _, group := range groups {
			allowedGroups[group.Id] = true
		}
	}
	filtered := make([]model.DeviceGroupGrant, 0, len(grants))
	for _, grant := range grants {
		switch grant.GranteeType {
		case model.GranteeTypeUser:
			if allowedUsers[grant.GranteeId] {
				filtered = append(filtered, grant)
			}
		case model.GranteeTypeGroup:
			if allowedGroups[grant.GranteeId] {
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
