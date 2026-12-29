package model

// AccessPolicyID is the fixed primary key of the singleton access policy row.
const AccessPolicyID uint = 1

// Unassigned-device access modes stored in AccessPolicy.Unassigned. They
// mirror the HBBS MUST_LOGIN switch: any = everyone (anonymous included),
// logged_in = any authenticated account, admin_only = administrators only.
const (
	AccessUnassignedAny       = "any"
	AccessUnassignedLoggedIn  = "logged_in"
	AccessUnassignedAdminOnly = "admin_only"
)

// AccessUnassignedModeValid reports whether mode is one of the stored
// unassigned-device modes. An empty or unknown mode means the singleton policy
// is uninitialized, which the evaluator treats as fail-closed.
func AccessUnassignedModeValid(mode string) bool {
	switch mode {
	case AccessUnassignedAny, AccessUnassignedLoggedIn, AccessUnassignedAdminOnly:
		return true
	default:
		return false
	}
}

// AccessPolicy is the singleton global access policy (row 1).
//
// Unassigned is the mode applied to a device that has neither a verified user
// assignment nor a device group. The row is initialized only from the actual
// HBBS MUST_LOGIN value when a later package activates it; no schema default
// grants access. An empty or unknown value means uninitialized, and the
// evaluator treats it as fail-closed: every unassigned device is denied.
//
// SwitchBypass lets a live switch grant convert pure permission denials into
// an allow (see EvaluateAccess). It defaults to false, so a switch code never
// widens access until an administrator opts in. It is initialized and edited
// only by a later admin stage: no current endpoint creates or changes it.
//
// RequireDeployment gates only NEW registrations: when true, HBBS must present
// a matching unconsumed deployment record for the registering peer id (see the
// deploy-consume or legacy deploy-policy internal command; deploy-consume can
// issue the deployment grant/receipt) before it accepts the registration. It
// defaults to false. Enabling it does not cancel, rewrite or re-check existing
// registrations: they keep working, and the requirement applies to a later
// registration attempt. The deployment record is created by
// POST /api/devices/deploy.
type AccessPolicy struct {
	Id                uint   `json:"id" gorm:"primaryKey;autoIncrement:false"`
	Unassigned        string `json:"unassigned" gorm:"default:'';not null"`
	SwitchBypass      bool   `json:"switch_bypass" gorm:"default:false;not null"`
	RequireDeployment bool   `json:"require_deployment" gorm:"default:false;not null"`
}

// UserGroupRule is one directional group-to-group access rule: when a row
// exists, a member of FromGroupId may access a device assigned to a member of
// ToGroupId. The row itself is the grant; there is no allow/deny flag, so a
// missing row grants nothing and is not a global denial. The reverse direction
// is a separate row and is never implied. Access within one group is not
// implicit either: a member of group G needs an explicit G -> G row to access
// another member's device.
type UserGroupRule struct {
	IdModel
	FromGroupId uint `json:"from_group_id" gorm:"not null;uniqueIndex:idx_user_group_rule_direction"`
	ToGroupId   uint `json:"to_group_id" gorm:"not null;uniqueIndex:idx_user_group_rule_direction"`
	TimeModel
}

// GranteeType selects what a DeviceGroupGrant grants access to.
type GranteeType string

const (
	GranteeTypeUser  GranteeType = "user"
	GranteeTypeGroup GranteeType = "group"
)

// DeviceGroupGrant grants one user or one user group access to every device
// carrying DeviceGroupId. A grant is additive: it never removes an access a
// user assignment already allows.
type DeviceGroupGrant struct {
	IdModel
	DeviceGroupId uint        `json:"device_group_id" gorm:"not null;uniqueIndex:idx_device_group_grant"`
	GranteeType   GranteeType `json:"grantee_type" gorm:"size:16;not null;uniqueIndex:idx_device_group_grant"`
	GranteeId     uint        `json:"grantee_id" gorm:"not null;uniqueIndex:idx_device_group_grant"`
	TimeModel
}

// UserGroupRuleList is one page of directional group rules.
type UserGroupRuleList struct {
	UserGroupRules []*UserGroupRule `json:"list"`
	Pagination
}

// DeviceGroupGrantList is one page of device-group grants.
type DeviceGroupGrantList struct {
	DeviceGroupGrants []*DeviceGroupGrant `json:"list"`
	Pagination
}

// AccessRoute names the connection path a decision is made for. It is
// reserved for later path-specific rules (punch, relay, local, switch): the
// current matrix is route-independent and no route may change a decision.
type AccessRoute string

const (
	AccessRoutePunch  AccessRoute = "punch"
	AccessRouteRelay  AccessRoute = "relay"
	AccessRouteLocal  AccessRoute = "local"
	AccessRouteSwitch AccessRoute = "switch"
)

// AccessSubject is the requester of one access decision. Anonymous means no
// authenticated identity at all; the user, group and admin fields are then
// ignored by the evaluator. SwitchAuthorized means this request presented a
// switch code with a live registered verifier; it is only an input to the
// SwitchBypass rule and never grants access on its own.
type AccessSubject struct {
	UserId  uint
	GroupId uint
	IsAdmin bool
	// IsGlobalStaff is derived from the persisted role, not the organization id.
	IsGlobalStaff    bool
	Anonymous        bool
	SwitchAuthorized bool
	// OrganizationId is the requester's validated organization when
	// OrganizationIsolation is enabled; 0 for global staff and unscoped
	// accounts.
	OrganizationId uint
	// GroupOrganizationId is the stored organization of GroupId when GroupId
	// is non-zero.
	GroupOrganizationId uint
}

// AccessTarget is the permission-relevant projection of one device
// registration. The caller loads it from a registration row matched by GUID
// and leaves Matched false for any row that is not a matched registration.
//
// AssignedUserGroupId is the group of the verified assigned user and
// AssignedUserBlocked is true when that account is disabled or no longer
// exists. AssignedGroupId is the device group of the device. AssignmentState
// is the stored PeerAssignmentState; a stored owner is a permission only with
// PeerAssignmentStateVerified.
type AccessTarget struct {
	Matched             bool
	Disabled            bool
	AssignedUserId      uint
	AssignedUserGroupId uint
	AssignedUserBlocked bool
	// AssignedUserGlobalStaff is derived from the persisted owner's role.
	AssignedUserGlobalStaff bool
	AssignedGroupId         uint
	AssignmentState         int
	// OrganizationId is the peer's derived organization when organization
	// isolation is enabled; 0 for unowned/server-level rows.
	OrganizationId uint
	// OwnerOrganizationId validates the verified owner. OwnerGroupOrganizationId
	// validates its group for organization-member ACL paths.
	OwnerOrganizationId      uint
	OwnerGroupOrganizationId uint
	// DeviceGroupOrganizationId validates AssignedGroupId against
	// OrganizationId.
	DeviceGroupOrganizationId uint
	// DeviceGroupOrganizationKnown is true only when AssignedGroupId resolved.
	DeviceGroupOrganizationKnown bool
}

// AccessRules is the policy configuration one decision reads. The zero value
// is fail-closed: no unassigned mode, no allow rule and no grant.
type AccessRules struct {
	// Unassigned is AccessPolicy.Unassigned; empty or unknown means
	// uninitialized and denies every unassigned device.
	Unassigned string
	// SwitchBypass is AccessPolicy.SwitchBypass: whether a live switch grant
	// may convert a pure permission denial into an allow.
	SwitchBypass bool
	// UserGroupAllow is the directional allow lookup:
	// UserGroupAllow[fromGroupId][toGroupId].
	UserGroupAllow map[uint]map[uint]bool
	// DeviceGroupUserGrants is DeviceGroupUserGrants[deviceGroupId][userId].
	DeviceGroupUserGrants map[uint]map[uint]bool
	// DeviceGroupGroupGrants is DeviceGroupGroupGrants[deviceGroupId][groupId].
	DeviceGroupGroupGrants map[uint]map[uint]bool
	// OrganizationIsolation enables fail-closed organization checks. It is
	// false for the legacy single-tenant behavior and for direct model tests
	// that do not populate organization fields.
	OrganizationIsolation bool
	// DefaultOrganizationId is the lowest-id (default) organization id when
	// OrganizationIsolation is enabled. The narrow global-staff own-device
	// exception uses it to recognize legacy device groups attributed to the
	// default organization; 0 means unknown and grants no organization group.
	DefaultOrganizationId uint
}

// addLookup records one outer/inner pair in a nested lookup, allocating as
// needed.
func addLookup(m map[uint]map[uint]bool, outer, inner uint) map[uint]map[uint]bool {
	if m == nil {
		m = make(map[uint]map[uint]bool)
	}
	if m[outer] == nil {
		m[outer] = make(map[uint]bool)
	}
	m[outer][inner] = true
	return m
}

// NewAccessRules builds the evaluator rules from the policy row and the stored
// rule/grant rows. A missing policy row is the zero AccessPolicy, so the
// unassigned mode stays uninitialized. Rows with a zero id or an unknown
// grantee type are ignored: they can never grant access.
func NewAccessRules(policy AccessPolicy, userRules []UserGroupRule, grants []DeviceGroupGrant) AccessRules {
	rules := AccessRules{Unassigned: policy.Unassigned, SwitchBypass: policy.SwitchBypass}
	for _, rule := range userRules {
		if rule.FromGroupId == 0 || rule.ToGroupId == 0 {
			continue
		}
		rules.UserGroupAllow = addLookup(rules.UserGroupAllow, rule.FromGroupId, rule.ToGroupId)
	}
	for _, grant := range grants {
		if grant.DeviceGroupId == 0 || grant.GranteeId == 0 {
			continue
		}
		switch grant.GranteeType {
		case GranteeTypeUser:
			rules.DeviceGroupUserGrants = addLookup(rules.DeviceGroupUserGrants, grant.DeviceGroupId, grant.GranteeId)
		case GranteeTypeGroup:
			rules.DeviceGroupGroupGrants = addLookup(rules.DeviceGroupGroupGrants, grant.DeviceGroupId, grant.GranteeId)
		}
	}
	return rules
}

func (r AccessRules) userGroupAllows(from, to uint) bool {
	return r.UserGroupAllow[from][to]
}

func (r AccessRules) deviceGroupAllowsUser(deviceGroupId, userId uint) bool {
	return r.DeviceGroupUserGrants[deviceGroupId][userId]
}

func (r AccessRules) deviceGroupAllowsGroup(deviceGroupId, groupId uint) bool {
	return r.DeviceGroupGroupGrants[deviceGroupId][groupId]
}

// AccessReason is the enumerated outcome of one access decision. Allow
// reasons name the path that granted access; deny reasons distinguish the
// global denials, the missing permissions and the registration states.
type AccessReason string

const (
	// Allow reasons.
	AccessReasonOwnDevice             AccessReason = "own_device"
	AccessReasonUserGroupRule         AccessReason = "user_group_rule"
	AccessReasonDeviceGroupUserGrant  AccessReason = "device_group_user_grant"
	AccessReasonDeviceGroupGroupGrant AccessReason = "device_group_group_grant"
	AccessReasonUnassignedAny         AccessReason = "unassigned_any"
	AccessReasonUnassignedLoggedIn    AccessReason = "unassigned_logged_in"
	AccessReasonUnassignedAdminOnly   AccessReason = "unassigned_admin_only"
	// AccessReasonSwitchBypass allows a request whose only obstacle was a
	// pure permission denial, because it presented a live switch grant while
	// AccessPolicy.SwitchBypass was enabled.
	AccessReasonSwitchBypass AccessReason = "switch_bypass"

	// Deny reasons from the matrix.
	AccessReasonTargetInvalid                 AccessReason = "target_invalid"
	AccessReasonTargetDisabled                AccessReason = "target_disabled"
	AccessReasonAssignedUserUnverified        AccessReason = "assigned_user_unverified"
	AccessReasonAssignmentInvalid             AccessReason = "assignment_invalid"
	AccessReasonAssignedUserBlocked           AccessReason = "assigned_user_blocked"
	AccessReasonNoGrant                       AccessReason = "no_grant"
	AccessReasonAnonymousAssigned             AccessReason = "anonymous_assigned"
	AccessReasonUnassignedPolicyUninitialized AccessReason = "unassigned_policy_uninitialized"
	AccessReasonUnassignedLoginRequired       AccessReason = "unassigned_login_required"
	AccessReasonUnassignedAdminRequired       AccessReason = "unassigned_admin_required"

	// Requester, registration-state and failure reasons returned by the
	// service.
	AccessReasonOperatorMissing         AccessReason = "operator_missing"
	AccessReasonOperatorDisabled        AccessReason = "operator_disabled"
	AccessReasonTargetStatusUnknown     AccessReason = "target_status_unknown"
	AccessReasonRegistrationMissing     AccessReason = "registration_missing"
	AccessReasonRegistrationQuarantined AccessReason = "registration_quarantined"
	AccessReasonRegistrationGone        AccessReason = "registration_gone"
	AccessReasonEvaluationError         AccessReason = "evaluation_error"
	// AccessReasonOrganizationDenied fails closed when organization isolation
	// is enabled and the subject, target, owner, group or device group
	// organizations are missing, zero, inconsistent or cross-organization,
	// apart from the narrow global-staff own-device exception in EvaluateAccess.
	AccessReasonOrganizationDenied AccessReason = "organization_denied"
	// AccessReasonSessionInvalid denies an admission whose session claim
	// cannot be trusted: a token that is missing, unknown, revoked, expired or
	// owned by another account, a claimed operator without a token, or a
	// presented token without a claimed operator. Admission never falls back
	// to anonymous after a failed session check.
	AccessReasonSessionInvalid AccessReason = "session_invalid"
)

// AccessDecision is one ACL verdict. Allow false is a denial even when Reason
// is empty.
type AccessDecision struct {
	Allow  bool         `json:"allow"`
	Reason AccessReason `json:"reason"`
}

// EvaluateAccess applies the A06 access matrix to one subject and one device
// target. It is pure: every input is explicit and no database is read.
//
// Precedence, first match wins:
//
//  1. The target must be a matched registration, otherwise deny
//     (target_invalid).
//  2. A disabled device denies (target_disabled).
//  3. A stored owner without a verified assignment denies
//     (assigned_user_unverified); a non-none assignment state without an owner
//     denies (assignment_invalid). Neither falls through to the global policy.
//  4. A blocked (disabled or missing) assigned user denies
//     (assigned_user_blocked), even when a group rule or device-group grant
//     would allow.
//  5. A target with neither a verified owner nor a device group is unassigned
//     and uses the global policy: any allows everyone, logged_in requires an
//     authenticated subject, admin_only requires an administrator, and an
//     empty or unknown mode denies (unassigned_policy_uninitialized).
//  6. Otherwise the target is managed. Anonymous subjects never get
//     assigned-user rights: on an owner-assigned device they deny
//     (anonymous_assigned), and a device-group-only target has no
//     identity-based grant for them (no_grant).
//  7. With OrganizationIsolation enabled, managed devices require a valid
//     subject organization equal to the target's derived organization, and
//     the target owner, owner group and device group organizations must be
//     consistent; missing, zero or cross-organization values deny with
//     organization_denied, except for a global-staff subject's direct
//     own-device access to its own live verified org-zero peer when the device
//     group is absent, resolved as org-zero, or belongs to the default
//     organization. The owner user group does not provide access or gate that
//     direct identity check. Unassigned devices keep the global policy above.
//  8. A verified owner allows its own user (own_device) and a member of a
//     group with a directional allow rule into the owner's group
//     (user_group_rule).
//  9. A device group allows a direct user grant (device_group_user_grant) or a
//     grant to the subject's group (device_group_group_grant).
//  10. Owner paths and device-group paths are a union: any allow wins, while
//     the global denials above win over all of them. An administrator has no
//     implicit exception on a managed device.
//
// A switch grant is applied last and only over the pure permission denials
// (no_grant, anonymous_assigned, unassigned_login_required,
// unassigned_admin_required): with rules.SwitchBypass and a SwitchAuthorized
// subject they become an allow with switch_bypass. Every validity or state
// denial above (target_invalid, target_disabled, assigned_user_unverified,
// assignment_invalid, assigned_user_blocked) keeps its reason, and a service
// denial never reaches this function.
func EvaluateAccess(subject AccessSubject, target AccessTarget, rules AccessRules) AccessDecision {
	decision := evaluateAccess(subject, target, rules)
	if !decision.Allow && rules.SwitchBypass && subject.SwitchAuthorized &&
		switchBypassable(decision.Reason) {
		return AccessDecision{Allow: true, Reason: AccessReasonSwitchBypass}
	}
	return decision
}

// switchBypassable reports whether reason is a pure permission denial, the
// only class a switch bypass may convert. Validity, registration, requester
// and failure reasons are deliberately absent.
func switchBypassable(reason AccessReason) bool {
	switch reason {
	case AccessReasonNoGrant,
		AccessReasonAnonymousAssigned,
		AccessReasonUnassignedLoginRequired,
		AccessReasonUnassignedAdminRequired:
		return true
	default:
		return false
	}
}

// evaluateAccess applies the A06 access matrix before the switch-bypass
// conversion.
func evaluateAccess(subject AccessSubject, target AccessTarget, rules AccessRules) AccessDecision {
	deny := func(reason AccessReason) AccessDecision { return AccessDecision{Reason: reason} }
	allow := func(reason AccessReason) AccessDecision {
		return AccessDecision{Allow: true, Reason: reason}
	}

	if !target.Matched {
		return deny(AccessReasonTargetInvalid)
	}
	if target.Disabled {
		return deny(AccessReasonTargetDisabled)
	}
	assigned := target.AssignedUserId > 0
	switch {
	case assigned && target.AssignmentState != PeerAssignmentStateVerified:
		return deny(AccessReasonAssignedUserUnverified)
	case !assigned && target.AssignmentState != PeerAssignmentStateNone:
		return deny(AccessReasonAssignmentInvalid)
	}
	if assigned && target.AssignedUserBlocked {
		return deny(AccessReasonAssignedUserBlocked)
	}

	if !assigned && target.AssignedGroupId == 0 {
		return evaluateUnassignedAccess(subject, rules.Unassigned)
	}

	if rules.OrganizationIsolation && globalStaffOwnsDevice(subject, target, rules) {
		return allow(AccessReasonOwnDevice)
	}
	if rules.OrganizationIsolation {
		if subject.OrganizationId == 0 ||
			target.OrganizationId == 0 ||
			subject.OrganizationId != target.OrganizationId {
			return deny(AccessReasonOrganizationDenied)
		}
		if subject.GroupId != 0 && subject.GroupOrganizationId != subject.OrganizationId {
			return deny(AccessReasonOrganizationDenied)
		}
		if assigned {
			if target.OwnerOrganizationId != target.OrganizationId {
				return deny(AccessReasonOrganizationDenied)
			}
			if target.AssignedUserGroupId != 0 && target.OwnerGroupOrganizationId != target.OrganizationId {
				return deny(AccessReasonOrganizationDenied)
			}
		}
		if target.AssignedGroupId != 0 && target.DeviceGroupOrganizationId != target.OrganizationId {
			return deny(AccessReasonOrganizationDenied)
		}
	}
	if subject.Anonymous {
		if assigned {
			return deny(AccessReasonAnonymousAssigned)
		}
		return deny(AccessReasonNoGrant)
	}
	if assigned {
		if subject.UserId == target.AssignedUserId {
			return allow(AccessReasonOwnDevice)
		}
		if subject.GroupId != 0 && target.AssignedUserGroupId != 0 &&
			rules.userGroupAllows(subject.GroupId, target.AssignedUserGroupId) {
			return allow(AccessReasonUserGroupRule)
		}
	}
	if target.AssignedGroupId != 0 {
		if subject.UserId != 0 && rules.deviceGroupAllowsUser(target.AssignedGroupId, subject.UserId) {
			return allow(AccessReasonDeviceGroupUserGrant)
		}
		if subject.GroupId != 0 && rules.deviceGroupAllowsGroup(target.AssignedGroupId, subject.GroupId) {
			return allow(AccessReasonDeviceGroupGroupGrant)
		}
	}
	return deny(AccessReasonNoGrant)
}

// evaluateUnassignedAccess applies the global policy to a device without any
// assignment. An empty or unknown mode is uninitialized and denies.
func evaluateUnassignedAccess(subject AccessSubject, mode string) AccessDecision {
	switch mode {
	case AccessUnassignedAny:
		return AccessDecision{Allow: true, Reason: AccessReasonUnassignedAny}
	case AccessUnassignedLoggedIn:
		if subject.Anonymous {
			return AccessDecision{Reason: AccessReasonUnassignedLoginRequired}
		}
		return AccessDecision{Allow: true, Reason: AccessReasonUnassignedLoggedIn}
	case AccessUnassignedAdminOnly:
		if !subject.Anonymous && subject.IsAdmin {
			return AccessDecision{Allow: true, Reason: AccessReasonUnassignedAdminOnly}
		}
		return AccessDecision{Reason: AccessReasonUnassignedAdminRequired}
	default:
		return AccessDecision{Reason: AccessReasonUnassignedPolicyUninitialized}
	}
}

// globalStaffOwnsDevice is the narrow organization-isolation exception for a
// persisted global staff member's direct ownership of a verified device.
// It ignores the owner's user group and accepts only an absent device group,
// a confirmed org-zero device group, or a device group of the default
// organization (legacy attribution); no group-based permission reaches this
// path.
func globalStaffOwnsDevice(subject AccessSubject, target AccessTarget, rules AccessRules) bool {
	if subject.Anonymous || !subject.IsGlobalStaff || !target.AssignedUserGlobalStaff ||
		subject.UserId == 0 || subject.UserId != target.AssignedUserId {
		return false
	}
	if subject.OrganizationId != 0 || target.OrganizationId != 0 || target.OwnerOrganizationId != 0 {
		return false
	}
	if target.AssignedGroupId == 0 {
		return true
	}
	if !target.DeviceGroupOrganizationKnown {
		return false
	}
	return target.DeviceGroupOrganizationId == 0 ||
		(rules.DefaultOrganizationId != 0 && target.DeviceGroupOrganizationId == rules.DefaultOrganizationId)
}
