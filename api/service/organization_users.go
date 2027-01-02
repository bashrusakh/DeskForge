package service

import (
	"errors"
	"slices"
	"strconv"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

var (
	ErrOrgUserIDInvalid          = errors.New("organization user id is required")
	ErrOrgUserNoUpdate           = errors.New("no organization user fields to update")
	ErrOrgUserUsernameInvalid    = errors.New("username must be 2 to 32 characters after formatting")
	ErrOrgUserUsernameExists     = errors.New("username already exists")
	ErrOrgUserPasswordInvalid    = errors.New("password must be 4 to 32 characters")
	ErrOrgUserStatusInvalid      = errors.New("user status must be 1 or 2")
	ErrOrgUserStatusNotAllowed   = errors.New("status cannot be changed by user update")
	ErrOrgUserOrgRoleInvalid     = errors.New("org_role is not valid")
	ErrOrgUserRoleForbidden      = errors.New("global roles cannot be assigned here")
	ErrOrgUserGroupInvalid       = errors.New("group must belong to the organization")
	ErrOrgUserSelfRoleChange     = errors.New("cannot change your own organization role")
	ErrOrgUserSelfStatusChange   = errors.New("cannot change your own status")
	ErrOrgUserSelfDelete         = errors.New("cannot delete your own account")
	ErrOrgUserLastAdmin          = errors.New("the last active organization administrator cannot be demoted, disabled or deleted")
	ErrOrgUserVerifiedAssignment = errors.New("account still has verified device assignments")
)

type orgEntitlementError struct {
	code    string
	message string
}

func (e *orgEntitlementError) Error() string              { return e.message }
func (e *orgEntitlementError) EntitlementCode() string    { return e.code }
func (e *orgEntitlementError) EntitlementMessage() string { return e.message }

var (
	ErrOrgSeatLimitExceeded  = &orgEntitlementError{code: EntitlementCodeQuota, message: "organization seat limit exceeded"}
	ErrOrgUsersQuotaExceeded = &orgEntitlementError{code: EntitlementCodeQuota, message: "user quota exceeded"}
	ErrOrgLicenseExpired     = &orgEntitlementError{code: EntitlementCodeLicenseExpired, message: "license expired"}
)

type OrgUserCreateInput struct {
	Username string
	Email    string
	Nickname string
	Remark   string
	Password string
	GroupId  uint
	OrgRole  *string
	Status   *int
	Role     string
}

// OrgUserUpdateInput carries optional fields; nil omits a field. Status and
// Role are accepted only so injected forbidden values can be rejected.
type OrgUserUpdateInput struct {
	Id       uint
	Username *string
	Email    *string
	Nickname *string
	Remark   *string
	GroupId  *uint
	OrgRole  *string
	Status   *int
	Role     string
}

type OrgUserStatusInput struct {
	Id     uint
	Status model.StatusCode
}

type OrgUserDeleteInput struct {
	Id        uint
	Permanent bool
}

type OrgUserPasswordInput struct {
	Id       uint
	Password string
}

func formatOrgUsername(raw string) string {
	return (&UserService{}).formatUsername(raw)
}

func validateOrgUsername(raw string) (string, error) {
	formatted := formatOrgUsername(raw)
	n := utf8.RuneCountInString(formatted)
	if n < 2 || n > 32 {
		return "", ErrOrgUserUsernameInvalid
	}
	return formatted, nil
}

func validateOrgPassword(password string) error {
	n := utf8.RuneCountInString(password)
	if n < 4 || n > 32 {
		return ErrOrgUserPasswordInvalid
	}
	return nil
}

func validateOrgRole(raw string) (string, error) {
	if !model.ValidOrganizationRole(raw) {
		return "", ErrOrgUserOrgRoleInvalid
	}
	return raw, nil
}

func validateOrgUserRoleInjection(role string) error {
	if role != "" && role != string(model.RoleSelfService) {
		return ErrOrgUserRoleForbidden
	}
	return nil
}

func parseOrgUserStatus(status int) (model.StatusCode, error) {
	switch model.StatusCode(status) {
	case model.COMMON_STATUS_ENABLE, model.COMMON_STATUS_DISABLED:
		return model.StatusCode(status), nil
	default:
		return 0, ErrOrgUserStatusInvalid
	}
}

func orgUserStatusName(status model.StatusCode) string {
	if status == model.COMMON_STATUS_ENABLE {
		return "enabled"
	}
	return "disabled"
}

func orgUserOccupiesSeat(role model.Role, orgRole string, status model.StatusCode) bool {
	return role == model.RoleSelfService &&
		model.OrgRoleOccupiesSeat(orgRole) &&
		status == model.COMMON_STATUS_ENABLE
}

func orgUserIsActiveAdmin(user *model.User) bool {
	return user != nil && user.Role == model.RoleSelfService &&
		user.OrgRole == model.OrgRoleAdmin && user.Status == model.COMMON_STATUS_ENABLE
}

func orgUserRoleIsActiveAdmin(orgRole string) bool {
	return orgRole == model.OrgRoleAdmin
}

func withOrgUserMutation(db *gorm.DB, actorID uint, scope Scope, requiredPermission model.OrgPermission, fn func(*gorm.DB, *model.Organization, *model.User, Entitlements) error) error {
	return withOrgUserMutationGuards(db, actorID, scope, false, requiredPermission, fn)
}

// withOrgUserMutationGuards serializes organization user mutations under the
// organization UPDATE lock. When checksGlobalQuota is set the global guard is
// taken first (only while commercial enforcement is active) because the
// mutation also checks the global users quota. The actor's persisted role is
// revalidated against requiredPermission under that same lock.
func withOrgUserMutationGuards(db *gorm.DB, actorID uint, scope Scope, checksGlobalQuota bool, requiredPermission model.OrgPermission, fn func(*gorm.DB, *model.Organization, *model.User, Entitlements) error) error {
	if db == nil {
		return errors.New("organization user operation: database is nil")
	}
	if err := scope.RequireOrg(); err != nil {
		return err
	}
	if actorID == 0 {
		return ErrOrgContextDenied
	}
	for attempt := 0; attempt < 2; attempt++ {
		needsGlobalGuard := false
		if checksGlobalQuota {
			pre, err := effectiveEntitlementsForTx(db)
			if err != nil {
				return err
			}
			needsGlobalGuard = pre.Enforced
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			if needsGlobalGuard {
				if err := LockMutationGuardGlobal(tx); err != nil {
					return err
				}
			}
			org, actor, err := lockOrgAndActorForMutation(tx, actorID, scope.OrgId, requiredPermission)
			if err != nil {
				return err
			}
			ent, err := evaluateMutationEntitlementsTx(tx, checksGlobalQuota, needsGlobalGuard)
			if err != nil {
				return err
			}
			return fn(tx, org, actor, ent)
		})
		if errors.Is(err, errMutationGuardRetry) {
			continue
		}
		return err
	}
	return errMutationGuardRetry
}

func lockOrgAndActorForMutation(tx *gorm.DB, actorID, orgID uint, requiredPermission model.OrgPermission) (*model.Organization, *model.User, error) {
	org, err := LockOrganizationForUpdate(tx, orgID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, ErrOrgContextDenied
		}
		return nil, nil, err
	}
	if org.Status != model.OrganizationStatusEnabled {
		return nil, nil, ErrOrganizationDisabled
	}
	var actor model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&actor, actorID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, ErrOrgContextDenied
		}
		return nil, nil, err
	}
	if actor.Status != model.COMMON_STATUS_ENABLE {
		return nil, nil, ErrOrgContextDenied
	}
	if actor.Role == model.RoleAdmin {
		return org, &actor, nil
	}
	if actor.Role != model.RoleSelfService || actor.OrganizationId != org.Id ||
		!model.ValidOrganizationRole(actor.OrgRole) {
		return nil, nil, ErrOrgContextDenied
	}
	if !model.HasOrgPermission(actor.OrgRole, requiredPermission) {
		return nil, nil, ErrOrgPermissionDenied
	}
	return org, &actor, nil
}

func orgRoleCoversPermissions(actorRole, targetRole string) bool {
	for _, required := range model.OrgPermissions(targetRole) {
		if !model.HasOrgPermission(actorRole, required) {
			return false
		}
	}
	return true
}

func requireOrgTargetPrivilege(actor, target *model.User) error {
	if actor != nil && actor.Role == model.RoleAdmin {
		return nil
	}
	if actor == nil || target == nil || !orgRoleCoversPermissions(actor.OrgRole, target.OrgRole) {
		return ErrOrgPermissionDenied
	}
	return nil
}

func requireOrgRoleAssignment(actor *model.User, targetRole string) error {
	if actor != nil && actor.Role == model.RoleAdmin {
		return nil
	}
	if actor == nil || !model.HasOrgPermission(actor.OrgRole, model.OrgPermissionRolesAssign) {
		return ErrOrgPermissionDenied
	}
	if !slices.Contains(model.AssignableOrgRoles(actor.OrgRole), targetRole) {
		return ErrOrgPermissionDenied
	}
	return nil
}

func lockOrgUserTarget(tx *gorm.DB, orgID, id uint) (*model.User, error) {
	var target model.User
	err := orgMemberQuery(tx.Model(&model.User{}), orgID).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		First(&target, id).Error
	if err != nil {
		return nil, err
	}
	return &target, nil
}

// countActiveOrgAdminsTx counts active organization administrators under the
// organization UPDATE lock. It intentionally reads rows without FOR UPDATE:
// the organization row serializes every role/status mutation.
func countActiveOrgAdminsTx(tx *gorm.DB, orgID uint) (int, error) {
	var count int64
	err := tx.Model(&model.User{}).
		Where("organization_id = ? AND role = ? AND org_role = ? AND status = ?",
			orgID, model.RoleSelfService, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE).
		Count(&count).Error
	return int(count), err
}

func resolveOrgUserGroup(tx *gorm.DB, orgID, groupID uint, allowDefault bool) (uint, error) {
	if groupID == 0 {
		if !allowDefault {
			return 0, ErrOrgUserGroupInvalid
		}
		id, err := DefaultGroupIdFor(tx, orgID)
		if err != nil {
			return 0, err
		}
		return id, nil
	}
	var group model.Group
	if err := tx.Where("id = ? AND organization_id = ?", groupID, orgID).First(&group).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, ErrOrgUserGroupInvalid
		}
		return 0, err
	}
	return group.Id, nil
}

func checkOrgUsernameAvailable(tx *gorm.DB, username string, excludeID uint) error {
	if organizationsFeatureEnabled() {
		_, err := identityUsernameKeyForWrite(tx, username, excludeID)
		return err
	}
	query := tx.Model(&model.User{}).Where("username = ?", username)
	if excludeID != 0 {
		query = query.Where("id <> ?", excludeID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrOrgUserUsernameExists
	}
	return nil
}

func effectiveEntitlementsForTx(tx *gorm.DB) (Entitlements, error) {
	svc := license()
	if svc == nil {
		return Entitlements{
			Profile:  model.LicenseProfileOff,
			Features: allKnownLicenseFeatures(),
			Quotas:   map[string]uint64{},
		}, nil
	}
	skew := svc.clockSkew()
	snap := &licenseSnapshot{profile: model.LicenseProfileOff}
	var activation model.LicenseActivation
	switch err := tx.Order("id asc").First(&activation).Error; {
	case err == nil:
		snap.profile = activation.Profile
	case errors.Is(err, gorm.ErrRecordNotFound):
	default:
		return Entitlements{}, err
	}
	var lic model.License
	switch err := tx.Order("id asc").First(&lic).Error; {
	case err == nil:
		snap.license = &lic
		snap.watermark = boundedLicenseWatermark(0, lic.LastSeenAt, &lic, skew)
	case errors.Is(err, gorm.ErrRecordNotFound):
	default:
		return Entitlements{}, err
	}
	return evaluateLicenseEntitlements(snap, svc.now(), skew), nil
}

// OrgMutationError rejects an organization user mutation only when commercial
// enforcement is active (profile on) and the effective license is expired.
func (e Entitlements) OrgMutationError() error {
	if e.Enforced && e.State == model.LicenseStateExpired {
		return ErrOrgLicenseExpired
	}
	return nil
}

func checkGlobalUsersQuotaTx(tx *gorm.DB, ent Entitlements, additional uint64) error {
	if additional == 0 || !ent.Enforced {
		return nil
	}
	limit, ok := ent.Quota(model.LicenseQuotaUsers)
	if !ok {
		return nil
	}
	var count int64
	if err := tx.Model(&model.User{}).Count(&count).Error; err != nil {
		return err
	}
	if uint64(count)+additional > limit {
		return ErrOrgUsersQuotaExceeded
	}
	return nil
}

func checkOrgSeatCapacityTx(tx *gorm.DB, org *model.Organization, oldOccupies, newOccupies bool) error {
	if !newOccupies || oldOccupies {
		return nil
	}
	if org == nil || org.SeatLimit <= 0 {
		return nil
	}
	used, err := countOrgSeats(tx, org.Id)
	if err != nil {
		return err
	}
	if used+1 > int64(org.SeatLimit) {
		return ErrOrgSeatLimitExceeded
	}
	return nil
}

func revokeOrgUserTokensTx(tx *gorm.DB, userID uint) (int64, error) {
	res := tx.Where("user_id = ?", userID).Delete(&model.UserToken{})
	return res.RowsAffected, res.Error
}

func mapOrgUserDuplicateError(err error) error {
	if isDuplicateKeyError(err) {
		return ErrOrgUserUsernameExists
	}
	return err
}

// CreateOrgUserAudited provisions one self-service member in the scoped
// organization. Password hashing and input validation happen before any lock;
// the organization row serializes seat and last-admin decisions.
func CreateOrgUserAudited(db *gorm.DB, actorID uint, scope Scope, input OrgUserCreateInput) (*model.User, error) {
	if err := validateOrgUserRoleInjection(input.Role); err != nil {
		return nil, err
	}
	username, err := validateOrgUsername(input.Username)
	if err != nil {
		return nil, err
	}
	orgRole := model.OrgRoleMember
	if input.OrgRole != nil {
		orgRole, err = validateOrgRole(*input.OrgRole)
		if err != nil {
			return nil, err
		}
	}
	status := model.COMMON_STATUS_ENABLE
	if input.Status != nil {
		status, err = parseOrgUserStatus(*input.Status)
		if err != nil {
			return nil, err
		}
	}
	passwordHash := ""
	if input.Password != "" {
		if err := validateOrgPassword(input.Password); err != nil {
			return nil, err
		}
		passwordHash, err = utils.EncryptPassword(input.Password)
		if err != nil {
			return nil, err
		}
	}
	var created *model.User
	err = withOrgUserMutationGuards(db, actorID, scope, true, model.OrgPermissionUsersCreate, func(tx *gorm.DB, org *model.Organization, actor *model.User, ent Entitlements) error {
		if orgRole != model.OrgRoleMember {
			if err := requireOrgRoleAssignment(actor, orgRole); err != nil {
				return err
			}
		}
		groupID, err := resolveOrgUserGroup(tx, org.Id, input.GroupId, true)
		if err != nil {
			return err
		}
		if err := checkOrgUsernameAvailable(tx, username, 0); err != nil {
			return err
		}
		newOccupies := orgUserOccupiesSeat(model.RoleSelfService, orgRole, status)
		if err := checkOrgSeatCapacityTx(tx, org, false, newOccupies); err != nil {
			return err
		}
		if err := checkGlobalUsersQuotaTx(tx, ent, 1); err != nil {
			return err
		}
		user := &model.User{
			Username:       username,
			Email:          input.Email,
			Nickname:       input.Nickname,
			Remark:         input.Remark,
			Password:       passwordHash,
			GroupId:        groupID,
			Role:           model.RoleSelfService,
			OrganizationId: org.Id,
			OrgRole:        orgRole,
			Status:         status,
		}
		if err := applyIdentityForCreate(tx, user, true); err != nil {
			return err
		}
		if err := tx.Create(user).Error; err != nil {
			return mapOrgUserDuplicateError(err)
		}
		if user.Id == 0 {
			return errors.New("create organization user: missing generated id")
		}
		var ctx ServerAuditContext
		ctx.State("org_role", user.OrgRole)
		ctx.Transition("status", "", orgUserStatusName(user.Status))
		ctx.Ids("group_id", 0, user.GroupId)
		if err := recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: org.Id,
			Operator:       actor,
			Action:         model.ServerAuditActionOrganizationUserCreate,
			ObjectId:       strconv.FormatUint(uint64(user.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		}); err != nil {
			return err
		}
		created = user
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// UpdateOrgUserAudited updates allowed profile, group and organization-role
// fields of a member. Status, global role and organization ownership are never
// writable through this operation.
func UpdateOrgUserAudited(db *gorm.DB, actorID uint, scope Scope, input OrgUserUpdateInput) (*model.User, error) {
	if input.Id == 0 {
		return nil, ErrOrgUserIDInvalid
	}
	if err := validateOrgUserRoleInjection(input.Role); err != nil {
		return nil, err
	}
	if input.Status != nil {
		return nil, ErrOrgUserStatusNotAllowed
	}
	if input.Username == nil && input.Email == nil && input.Nickname == nil &&
		input.Remark == nil && input.GroupId == nil && input.OrgRole == nil {
		return nil, ErrOrgUserNoUpdate
	}
	var username string
	var err error
	if input.Username != nil {
		username, err = validateOrgUsername(*input.Username)
		if err != nil {
			return nil, err
		}
	}
	var orgRole string
	if input.OrgRole != nil {
		orgRole, err = validateOrgRole(*input.OrgRole)
		if err != nil {
			return nil, err
		}
	}
	if input.GroupId != nil && *input.GroupId == 0 {
		return nil, ErrOrgUserGroupInvalid
	}
	var updated *model.User
	err = withOrgUserMutation(db, actorID, scope, model.OrgPermissionUsersUpdate, func(tx *gorm.DB, org *model.Organization, actor *model.User, _ Entitlements) error {
		target, err := lockOrgUserTarget(tx, org.Id, input.Id)
		if err != nil {
			return err
		}
		if target.Id == actor.Id && input.OrgRole != nil {
			return ErrOrgUserSelfRoleChange
		}
		if target.Id != actor.Id {
			if err := requireOrgTargetPrivilege(actor, target); err != nil {
				return err
			}
		}
		nextOrgRole := target.OrgRole
		if input.OrgRole != nil {
			nextOrgRole = orgRole
		}
		roleChanged := nextOrgRole != target.OrgRole
		if roleChanged {
			if err := requireOrgRoleAssignment(actor, nextOrgRole); err != nil {
				return err
			}
		}
		if roleChanged && orgUserIsActiveAdmin(target) && !orgUserRoleIsActiveAdmin(nextOrgRole) {
			activeAdmins, err := countActiveOrgAdminsTx(tx, org.Id)
			if err != nil {
				return err
			}
			if activeAdmins <= 1 {
				return ErrOrgUserLastAdmin
			}
		}
		updates := map[string]any{}
		var ctx ServerAuditContext
		var usernamePtr *string
		nextEmail := target.Email
		if input.Username != nil {
			if err := checkOrgUsernameAvailable(tx, username, target.Id); err != nil {
				return err
			}
			updates["username"] = username
			usernameCopy := username
			usernamePtr = &usernameCopy
			ctx.Count("username_changed", 1)
		}
		if input.Email != nil {
			updates["email"] = *input.Email
			nextEmail = *input.Email
			ctx.Count("email_changed", 1)
		}
		if err := writeIdentityKeysTx(tx, target, target.OrganizationId, usernamePtr, nextEmail, true); err != nil {
			return mapOrgUserDuplicateError(err)
		}
		if input.Nickname != nil {
			updates["nickname"] = *input.Nickname
			ctx.Count("nickname_changed", 1)
		}
		if input.Remark != nil {
			updates["remark"] = *input.Remark
			ctx.Count("remark_changed", 1)
		}
		if input.GroupId != nil {
			groupID, err := resolveOrgUserGroup(tx, org.Id, *input.GroupId, false)
			if err != nil {
				return err
			}
			if groupID != target.GroupId {
				updates["group_id"] = groupID
			}
			ctx.Ids("group_id", target.GroupId, groupID)
		}
		if roleChanged {
			updates["org_role"] = nextOrgRole
			ctx.Transition("org_role", target.OrgRole, nextOrgRole)
		}
		oldOccupies := orgUserOccupiesSeat(target.Role, target.OrgRole, target.Status)
		newOccupies := orgUserOccupiesSeat(target.Role, nextOrgRole, target.Status)
		if err := checkOrgSeatCapacityTx(tx, org, oldOccupies, newOccupies); err != nil {
			return err
		}
		if len(updates) > 0 {
			if err := tx.Model(target).Updates(updates).Error; err != nil {
				return mapOrgUserDuplicateError(err)
			}
		}
		if roleChanged {
			revoked, err := revokeOrgUserTokensTx(tx, target.Id)
			if err != nil {
				return err
			}
			ctx.Count("revoked_sessions", revoked)
		}
		if err := recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: org.Id,
			Operator:       actor,
			Action:         model.ServerAuditActionOrganizationUserUpdate,
			ObjectId:       strconv.FormatUint(uint64(target.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		}); err != nil {
			return err
		}
		var result model.User
		if err := tx.First(&result, target.Id).Error; err != nil {
			return err
		}
		updated = &result
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// UpdateOrgUserStatusAudited enables or blocks one member. Disabling revokes
// all target sessions/tokens in the same transaction.
func UpdateOrgUserStatusAudited(db *gorm.DB, actorID uint, scope Scope, input OrgUserStatusInput) (*model.User, error) {
	if input.Id == 0 {
		return nil, ErrOrgUserIDInvalid
	}
	newStatus, err := parseOrgUserStatus(int(input.Status))
	if err != nil {
		return nil, err
	}
	var updated *model.User
	err = withOrgUserMutation(db, actorID, scope, model.OrgPermissionUsersUpdate, func(tx *gorm.DB, org *model.Organization, actor *model.User, _ Entitlements) error {
		target, err := lockOrgUserTarget(tx, org.Id, input.Id)
		if err != nil {
			return err
		}
		if target.Id == actor.Id {
			return ErrOrgUserSelfStatusChange
		}
		if err := requireOrgTargetPrivilege(actor, target); err != nil {
			return err
		}
		if newStatus != model.COMMON_STATUS_ENABLE && orgUserIsActiveAdmin(target) {
			activeAdmins, err := countActiveOrgAdminsTx(tx, org.Id)
			if err != nil {
				return err
			}
			if activeAdmins <= 1 {
				return ErrOrgUserLastAdmin
			}
		}
		oldOccupies := orgUserOccupiesSeat(target.Role, target.OrgRole, target.Status)
		newOccupies := orgUserOccupiesSeat(target.Role, target.OrgRole, newStatus)
		if err := checkOrgSeatCapacityTx(tx, org, oldOccupies, newOccupies); err != nil {
			return err
		}
		oldStatus := target.Status
		if oldStatus != newStatus {
			if err := tx.Model(target).Update("status", newStatus).Error; err != nil {
				return err
			}
		}
		var ctx ServerAuditContext
		oldName, newName := orgUserStatusName(oldStatus), orgUserStatusName(newStatus)
		if oldName != newName {
			ctx.Transition("status", oldName, newName)
		} else {
			ctx.State("status", newName)
		}
		if newStatus == model.COMMON_STATUS_DISABLED {
			revoked, err := revokeOrgUserTokensTx(tx, target.Id)
			if err != nil {
				return err
			}
			ctx.Count("revoked_sessions", revoked)
		}
		if err := recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: org.Id,
			Operator:       actor,
			Action:         model.ServerAuditActionOrganizationUserStatus,
			ObjectId:       strconv.FormatUint(uint64(target.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		}); err != nil {
			return err
		}
		var result model.User
		if err := tx.First(&result, target.Id).Error; err != nil {
			return err
		}
		updated = &result
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// DeleteOrgUserAudited disables a member by default or permanently deletes it
// when requested. Both modes revoke the target's sessions/tokens; permanent
// deletion is refused while a verified device assignment exists.
func DeleteOrgUserAudited(db *gorm.DB, actorID uint, scope Scope, input OrgUserDeleteInput) error {
	if input.Id == 0 {
		return ErrOrgUserIDInvalid
	}
	return withOrgUserMutation(db, actorID, scope, model.OrgPermissionUsersDelete, func(tx *gorm.DB, org *model.Organization, actor *model.User, _ Entitlements) error {
		target, err := lockOrgUserTarget(tx, org.Id, input.Id)
		if err != nil {
			return err
		}
		if target.Id == actor.Id {
			return ErrOrgUserSelfDelete
		}
		if err := requireOrgTargetPrivilege(actor, target); err != nil {
			return err
		}
		if orgUserIsActiveAdmin(target) {
			activeAdmins, err := countActiveOrgAdminsTx(tx, org.Id)
			if err != nil {
				return err
			}
			if activeAdmins <= 1 {
				return ErrOrgUserLastAdmin
			}
		}
		if input.Permanent {
			var verified int64
			if err := tx.Model(&model.Peer{}).
				Where("user_id = ? AND assignment_state = ?", target.Id, model.PeerAssignmentStateVerified).
				Count(&verified).Error; err != nil {
				return err
			}
			if verified > 0 {
				return ErrOrgUserVerifiedAssignment
			}
			res := tx.Model(&model.Peer{}).
				Where("user_id = ? AND assignment_state <> ?", target.Id, model.PeerAssignmentStateVerified).
				Update("user_id", 0)
			if res.Error != nil {
				return res.Error
			}
			cleared := res.RowsAffected
			var remaining []model.Peer
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("user_id = ? AND assignment_state = ?", target.Id, model.PeerAssignmentStateVerified).
				Find(&remaining).Error; err != nil {
				return err
			}
			if len(remaining) > 0 {
				return ErrOrgUserVerifiedAssignment
			}
			revoked, err := revokeOrgUserTokensTx(tx, target.Id)
			if err != nil {
				return err
			}
			if err := tx.Where("user_id = ?", target.Id).Delete(&model.MFAChallenge{}).Error; err != nil {
				return err
			}
			if err := tx.Where("user_id = ?", target.Id).Delete(&model.UserThird{}).Error; err != nil {
				return err
			}
			if err := tx.Where("user_id = ?", target.Id).Delete(&model.AddressBook{}).Error; err != nil {
				return err
			}
			if err := tx.Where("user_id = ?", target.Id).Delete(&model.AddressBookCollection{}).Error; err != nil {
				return err
			}
			if err := tx.Where("user_id = ?", target.Id).Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
				return err
			}
			if err := tx.Where("grantee_type = ? AND grantee_id = ?", model.GranteeTypeUser, target.Id).
				Delete(&model.DeviceGroupGrant{}).Error; err != nil {
				return err
			}
			if err := tx.Delete(&model.User{}, target.Id).Error; err != nil {
				return err
			}
			var ctx ServerAuditContext
			ctx.State("mode", "delete")
			ctx.Count("revoked_sessions", revoked)
			ctx.Count("cleared_assignments", cleared)
			return recordServerAudit(tx, ServerAuditEntry{
				OrganizationId: org.Id,
				Operator:       actor,
				Action:         model.ServerAuditActionOrganizationUserDelete,
				ObjectId:       strconv.FormatUint(uint64(target.Id), 10),
				Result:         model.ServerAuditResultSuccess,
				Context:        ctx,
			})
		}
		oldName, newName := orgUserStatusName(target.Status), orgUserStatusName(model.COMMON_STATUS_DISABLED)
		if target.Status != model.COMMON_STATUS_DISABLED {
			if err := tx.Model(target).Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
				return err
			}
		}
		revoked, err := revokeOrgUserTokensTx(tx, target.Id)
		if err != nil {
			return err
		}
		var ctx ServerAuditContext
		ctx.State("mode", "disable")
		if oldName != newName {
			ctx.Transition("status", oldName, newName)
		} else {
			ctx.State("status", newName)
		}
		ctx.Count("revoked_sessions", revoked)
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: org.Id,
			Operator:       actor,
			Action:         model.ServerAuditActionOrganizationUserDelete,
			ObjectId:       strconv.FormatUint(uint64(target.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		})
	})
}

// ResetOrgUserPasswordAudited sets a new bcrypt hash and revokes every target
// session/token in the same transaction.
func ResetOrgUserPasswordAudited(db *gorm.DB, actorID uint, scope Scope, input OrgUserPasswordInput) (int64, error) {
	if input.Id == 0 {
		return 0, ErrOrgUserIDInvalid
	}
	if err := validateOrgPassword(input.Password); err != nil {
		return 0, err
	}
	passwordHash, err := utils.EncryptPassword(input.Password)
	if err != nil {
		return 0, err
	}
	var revoked int64
	err = withOrgUserMutation(db, actorID, scope, model.OrgPermissionUsersPasswordReset, func(tx *gorm.DB, org *model.Organization, actor *model.User, _ Entitlements) error {
		target, err := lockOrgUserTarget(tx, org.Id, input.Id)
		if err != nil {
			return err
		}
		if target.Id != actor.Id {
			if err := requireOrgTargetPrivilege(actor, target); err != nil {
				return err
			}
		}
		if err := tx.Model(target).Update("password", passwordHash).Error; err != nil {
			return err
		}
		n, err := revokeOrgUserTokensTx(tx, target.Id)
		if err != nil {
			return err
		}
		revoked = n
		var ctx ServerAuditContext
		ctx.Count("revoked_sessions", n)
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: org.Id,
			Operator:       actor,
			Action:         model.ServerAuditActionOrganizationUserPasswordReset,
			ObjectId:       strconv.FormatUint(uint64(target.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		})
	})
	if err != nil {
		return 0, err
	}
	return revoked, nil
}
