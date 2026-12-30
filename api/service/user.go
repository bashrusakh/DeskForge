package service

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

type UserService struct {
}

// ErrInvalidRole and ErrUsernameExists preserve the legacy account-creation
// validation errors while giving callers a sentinel to map bounded responses.
var (
	ErrInvalidRole    = errors.New("InvalidRole")
	ErrUsernameExists = errors.New("UsernameExists")
)

// InfoByIdChecked distinguishes an absent user from a database failure.
func (us *UserService) InfoByIdChecked(id uint) (*model.User, error) {
	if DB == nil {
		return nil, errors.New("load user: database is nil")
	}
	var u model.User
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
func (us *UserService) InfoById(id uint) *model.User {
	u, err := us.InfoByIdChecked(id)
	if err != nil || u == nil {
		return &model.User{}
	}
	return u
}

// InfoByUsername
func (us *UserService) InfoByUsername(un string) *model.User {
	u := &model.User{}
	DB.Where("username = ?", un).First(u)
	return u
}

// InfoByEmail
func (us *UserService) InfoByEmail(email string) *model.User {
	u := &model.User{}
	DB.Where("email = ?", email).First(u)
	return u
}

// InfoByUsernamePassword
func (us *UserService) InfoByUsernamePassword(username, password string) *model.User {
	if Config.Ldap.Enable {
		u, err := AllService.LdapService.Authenticate(username, password)
		if err == nil {
			return u
		}
		Logger.Error(fmt.Sprintf("LDAP authentication failed, %v", err))
		Logger.Warn("Fallback to local database")
	}
	u := &model.User{}
	DB.Where("username = ?", username).First(u)
	if u.Id == 0 {
		return u
	}
	ok, newHash, err := utils.VerifyPassword(u.Password, password)
	if err != nil || !ok {
		return &model.User{}
	}
	if newHash != "" {
		// Upgrade only the credential that was actually verified. A concurrent
		// password change must never be overwritten by a legacy hash migration.
		result := DB.Model(&model.User{}).Where("id = ? AND password = ?", u.Id, u.Password).Update("password", newHash)
		if result.Error != nil {
			return &model.User{}
		}
		if result.RowsAffected == 0 {
			// Another valid login may have upgraded the same password first.
			// Recheck the current credential rather than authenticating the
			// stale snapshot or retrying an unconditional write.
			var current model.User
			if err := DB.First(&current, u.Id).Error; err != nil {
				return &model.User{}
			}
			ok, replacement, err := utils.VerifyPassword(current.Password, password)
			if err != nil || !ok || replacement != "" {
				return &model.User{}
			}
			return &current
		}
		u.Password = newHash
	}
	return u
}

// InfoByAccessToken preserves the native client's existing fail-closed contract.
func (us *UserService) InfoByAccessToken(token string) (*model.User, *model.UserToken) {
	u, ut, _ := us.InfoByAccessTokenChecked(context.Background(), token)
	return u, ut
}

// InfoByAccessTokenChecked distinguishes an invalid session from a failed
// database query. Neither outcome grants access.
func (us *UserService) InfoByAccessTokenChecked(ctx context.Context, token string) (*model.User, *model.UserToken, error) {
	u := &model.User{}
	ut := &model.UserToken{}
	if err := DB.WithContext(ctx).Where("token = ?", token).First(ut).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return u, &model.UserToken{}, nil
		}
		return u, &model.UserToken{}, err
	}
	if ut.Id == 0 || ut.ExpiredAt < time.Now().Unix() {
		return u, ut, nil
	}
	if err := DB.WithContext(ctx).Where("id = ?", ut.UserId).First(u).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &model.User{}, ut, nil
		}
		return &model.User{}, &model.UserToken{}, err
	}
	// Block pre-policy sessions and sessions of newly promoted, unenrolled
	// administrators across both web and native API authentication. A disabled
	// organization invalidates its member sessions only when the organization
	// feature is enabled, preserving default-tenant behavior when it is off.
	if us.AdminMFAEnrollmentRequired(u) {
		return &model.User{}, &model.UserToken{}, nil
	}
	disabled, err := organizationDisabledForUser(DB.WithContext(ctx), u)
	if err != nil {
		return &model.User{}, &model.UserToken{}, err
	}
	if disabled {
		return &model.User{}, &model.UserToken{}, nil
	}
	return u, ut, nil
}

// GenerateToken token
func (us *UserService) GenerateToken(u *model.User) string {
	if len(Jwt.Key) > 0 {
		return Jwt.GenerateToken(u.Id)
	}
	b := make([]byte, 32)
	// crypto/rand.Read fills the buffer or returns an unrecoverable OS error.
	// Returning an empty token here would let the caller persist a useless
	// "" token and silently break auth; panic is safer than degraded auth.
	if _, err := crand.Read(b); err != nil {
		panic("crypto/rand failure generating user token: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// Login
func (us *UserService) Login(u *model.User, llog *model.LoginLog) *model.UserToken {
	// Legacy callers (e.g. registration) must never bypass an enabled factor.
	token, challenge, err := us.BeginLogin(u, llog)
	if err != nil || challenge != "" {
		return nil
	}
	return token
}

// CurUser
func (us *UserService) CurUser(c *gin.Context) *model.User {
	user, _ := c.Get("curUser")
	u, ok := user.(*model.User)
	if !ok {
		return nil
	}
	return u
}

// ListChecked distinguishes database errors from an empty directory.
func (us *UserService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.UserList, error) {
	res := &model.UserList{Users: []*model.User{}}
	res.SetRequest(page, pageSize)
	tx := DB.Model(&model.User{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Users).Error; err != nil {
		return res, err
	}
	return res, nil
}

// ListCheckedInScope pages directory accounts inside scope. Organization scope
// includes only valid non-global organization members; global scope keeps the
// legacy all-account listing.
func (us *UserService) ListCheckedInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.UserList, error) {
	res := &model.UserList{Users: []*model.User{}}
	res.SetRequest(page, pageSize)
	if scope.Global {
		if err := scope.Validate(); err != nil {
			return res, err
		}
		return us.ListChecked(page, pageSize, where)
	}
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return res, err
	}
	tx, err := ScopeQuery(DB.Model(&model.User{}), scope)
	if err != nil {
		return res, err
	}
	tx = orgMemberQuery(tx, scope.OrgId)
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Users).Error; err != nil {
		return res, err
	}
	return res, nil
}

// ListByIdsChecked distinguishes database errors from an empty user list.
func (us *UserService) ListByIdsChecked(ids []uint) ([]*model.User, error) {
	var res []*model.User
	if err := DB.Where("id in ?", ids).Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ListByIdsCheckedInScope filters users by scope; organization scope returns
// only valid non-global members of that organization.
func (us *UserService) ListByIdsCheckedInScope(scope Scope, ids []uint) ([]*model.User, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return us.ListByIdsChecked(ids)
	}
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return nil, err
	}
	var res []*model.User
	tx, err := ScopeQuery(DB.Model(&model.User{}), scope)
	if err != nil {
		return nil, err
	}
	tx = orgMemberQuery(tx, scope.OrgId)
	if err := tx.Where("id IN ?", ids).Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ListByGroupIdChecked pages a group's users and reports database failures.
func (us *UserService) ListByGroupIdChecked(groupId, page, pageSize uint) (*model.UserList, error) {
	return us.ListChecked(page, pageSize, func(tx *gorm.DB) {
		tx.Where("group_id = ?", groupId)
	})
}

// ListByGroupIdCheckedInScope pages a group's users inside scope.
func (us *UserService) ListByGroupIdCheckedInScope(scope Scope, groupId, page, pageSize uint) (*model.UserList, error) {
	if err := scope.Validate(); err != nil {
		return &model.UserList{Users: []*model.User{}}, err
	}
	return us.ListCheckedInScope(scope, page, pageSize, func(tx *gorm.DB) {
		tx.Where("group_id = ?", groupId)
	})
}

// ListIdAndNameByGroupIdChecked resolves group member identities for peer
// catalogs and reports database failures.
func (us *UserService) ListIdAndNameByGroupIdChecked(groupId uint) ([]*model.User, error) {
	var res []*model.User
	if err := DB.Model(&model.User{}).Where("group_id = ?", groupId).
		Select("id, username").Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ListIdAndNameByGroupIdCheckedInScope resolves group member identities inside
// scope.
func (us *UserService) ListIdAndNameByGroupIdCheckedInScope(scope Scope, groupId uint) ([]*model.User, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return us.ListIdAndNameByGroupIdChecked(groupId)
	}
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return nil, err
	}
	var res []*model.User
	tx, err := ScopeQuery(DB.Model(&model.User{}), scope)
	if err != nil {
		return nil, err
	}
	tx = orgMemberQuery(tx, scope.OrgId)
	if err := tx.Where("group_id = ?", groupId).
		Select("id, username").Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// CheckUserEnable
func (us *UserService) CheckUserEnable(u *model.User) bool {
	return u.Status == model.COMMON_STATUS_ENABLE
}

// Create
func (us *UserService) Create(u *model.User) error {
	// An omitted role is the least privileged account; an explicit unknown
	// role is rejected instead of being silently stored.
	if u.Role == "" {
		u.Role = model.RoleSelfService
	} else if !u.Role.Valid() {
		return ErrInvalidRole
	}
	if organizationsFeatureEnabled() && u.Role == model.RoleSelfService {
		// LdapService.IsUsernameExists does not dereference its receiver, so
		// production's embedded nil LdapService must still perform the query.
		if AllService != nil && Config != nil && AllService.LdapService.IsUsernameExists(u.Username) {
			return ErrUsernameExists
		}
		return provisionLegacyOrgUserByGroup(DB, u)
	}
	// Legacy self-service (flag off) and global staff accounts carry no
	// organization membership, regardless of caller-supplied values.
	u.OrganizationId = 0
	u.OrgRole = ""
	// The initial username should be formatted, and the username should be unique
	if us.IsUsernameExists(u.Username) {
		return ErrUsernameExists
	}
	u.Username = us.formatUsername(u.Username)
	// An account without a local password (e.g. pre-provisioned for SSO)
	// must not have a bcrypt hash of the empty string.
	if u.Password != "" {
		var err error
		u.Password, err = utils.EncryptPassword(u.Password)
		if err != nil {
			return err
		}
	}
	// Quota applies only to the creation of a new account; login, updates
	// and deletion of existing accounts are never blocked.
	return license().WithQuotas([]string{model.LicenseQuotaUsers}, func() error {
		return DB.Create(u).Error
	})
}

// Logout revokes only the presented token of this user. It never touches a
// peer row: device ownership is not derived from a session.
func (us *UserService) Logout(u *model.User, token string) error {
	return DB.Where("user_id = ? and token = ?", u.Id, token).Delete(&model.UserToken{}).Error
}

// Delete removes an account and its dependent rows and records one
// server-observed audit entry with the number of cleared device assignments.
// The audit write shares the deletion transaction, so a failed audit write
// rolls the whole deletion back and the entry never reports an uncommitted
// outcome. A transaction error alone does not prove the rollback, so the
// post-rollback entry is a verified failure or an unknown outcome.
func (us *UserService) Delete(u *model.User, operator *model.User) error {
	if u == nil || u.Id == 0 {
		return errors.New("invalid account")
	}
	var clearedAssignments int64
	var auditOrgID uint
	auditOrgKnown := false
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		current, counts, err := us.lockAccountMutation(tx, u.Id)
		if err != nil {
			return err
		}
		if organizationsFeatureEnabled() {
			auditOrgKnown = true
			if !isGlobalStaffRole(effectiveUserRole(current)) {
				auditOrgID = current.OrganizationId
			}
		}
		if err := us.checkRoleTransition(current, counts, model.RoleSelfService, current.Status); err != nil {
			return err
		}
		// A verified assignment is authoritative: never clear it silently.
		// Reassignment is a later administrative stage, so an account with a
		// verified assignment stays undeletable until then.
		var verifiedAssignments int64
		if err := tx.Model(&model.Peer{}).
			Where("user_id = ? AND assignment_state = ?", current.Id, model.PeerAssignmentStateVerified).
			Count(&verifiedAssignments).Error; err != nil {
			return err
		}
		if verifiedAssignments == 0 {
			// Clear only the owner, and never a verified assignment: the count
			// above is a snapshot, so an unconditional update could clear a
			// verified assignment created concurrently. Assignment state is
			// preserved for cleared rows: an unverified legacy row stays
			// unverified (fail-closed) and a none row stays none.
			res := tx.Model(&model.Peer{}).
				Where("user_id = ? AND assignment_state <> ?", current.Id, model.PeerAssignmentStateVerified).
				Update("user_id", 0)
			if res.Error != nil {
				return res.Error
			}
			clearedAssignments = res.RowsAffected
			// Re-check with a locking read: it is a current read on every
			// supported engine, unlike a plain count that on MySQL's
			// repeatable-read snapshot could miss a concurrently committed
			// assignment. If a verified assignment appeared after the count,
			// fail closed and roll back the whole deletion.
			var remaining []model.Peer
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("user_id = ? AND assignment_state = ?", current.Id, model.PeerAssignmentStateVerified).
				Find(&remaining).Error; err != nil {
				return err
			}
			verifiedAssignments = int64(len(remaining))
		}
		if verifiedAssignments > 0 {
			return fmt.Errorf("account still has %d verified device assignment(s); reassign the device(s) before deleting the account", verifiedAssignments)
		}
		if err := lockUserAddressBookCollections(tx, current.Id); err != nil {
			return err
		}
		if err := tx.Delete(current).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.MFAChallenge{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.UserThird{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBook{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBookCollection{}).Error; err != nil {
			return err
		}
		// Device-group grants name the account as grantee; they could never
		// grant access to a deleted account and would otherwise stay dangling.
		if err := tx.Where("grantee_type = ? AND grantee_id = ?", model.GranteeTypeUser, current.Id).
			Delete(&model.DeviceGroupGrant{}).Error; err != nil {
			return err
		}
		var context ServerAuditContext
		context.Count("cleared_assignments", clearedAssignments)
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: featureAuditOrganization(auditOrgID),
			Operator:       operator,
			Action:         model.ServerAuditActionUserDelete,
			ObjectId:       strconv.FormatUint(uint64(current.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        context,
		})
	})
	if outcome.txErr == nil {
		return nil
	}
	failureOrgID := uint(0)
	if auditOrgKnown {
		failureOrgID = auditOrgID
	}
	entry := serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: featureAuditOrganization(failureOrgID),
			Operator:       operator,
			Action:         model.ServerAuditActionUserDelete,
			ObjectId:       strconv.FormatUint(uint64(u.Id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), accountRollbackVerified(u.Id),
	)
	recordServerAuditBestEffort(entry)
	return outcome.txErr
}

// ErrSelfServiceEmailChangeDisabled rejects self-service email changes while
// organizations are enabled.
var ErrSelfServiceEmailChangeDisabled = errors.New("email change requires administrator")

// UpdateProfile writes only nickname when organizations are enabled (a non-empty
// different email is rejected; empty leaves the stored email unchanged);
// explicit Select keeps nickname clearing working.
func (us *UserService) UpdateProfile(id uint, nickname, email string) error {
	if organizationsFeatureEnabled() {
		requestedEmail := strings.TrimSpace(email)
		current, err := us.InfoByIdChecked(id)
		if err != nil {
			return err
		}
		if current == nil {
			return gorm.ErrRecordNotFound
		}
		if requestedEmail != "" && requestedEmail != strings.TrimSpace(current.Email) {
			return ErrSelfServiceEmailChangeDisabled
		}
		return DB.Model(&model.User{}).Where("id = ?", id).
			Select("nickname").
			Updates(map[string]interface{}{"nickname": nickname}).Error
	}
	return DB.Model(&model.User{}).Where("id = ?", id).
		Select("nickname", "email").
		Updates(map[string]interface{}{"nickname": nickname, "email": email}).Error
}

func (us *UserService) Update(u *model.User) error {
	return us.updateAccount(u, func(tx *gorm.DB, current *model.User) error {
		// Generic account updates (including LDAP sync) must not overwrite
		// concurrent authentication state loaded in an older user snapshot.
		return tx.Model(current).Omit("MFASecret", "MFARecovery", "MFALastStep", "MFAFailures", "MFABlockedUntil").Updates(u).Error
	})
}

// UpdateAdmin only writes fields accepted by the admin update form.
// Non-nil pointers allow clearing optional metadata without modifying omitted
// fields or the existing generic account/LDAP update contract.
func (us *UserService) UpdateAdmin(u *model.User, email, nickname, remark *string) error {
	return us.updateAccount(u, func(tx *gorm.DB, current *model.User) error {
		changes := struct {
			Username string
			Email    *string
			Nickname *string
			Avatar   string
			GroupId  uint
			Role     model.Role
			Status   model.StatusCode
			Remark   *string
		}{
			Username: u.Username, Email: email, Nickname: nickname,
			Avatar: u.Avatar, GroupId: u.GroupId, Role: u.Role,
			Status: u.Status, Remark: remark,
		}
		return tx.Model(current).Updates(changes).Error
	})
}

// Both mutation paths enforce the same locked last-active-admin invariant.
func (us *UserService) updateAccount(u *model.User, write func(*gorm.DB, *model.User) error) error {
	if u == nil || u.Id == 0 {
		return errors.New("invalid account")
	}
	// A zero status or empty role is omitted by the existing struct-update
	// contract. Validate explicit values without changing that contract.
	if u.Status != 0 && u.Status != model.COMMON_STATUS_ENABLE && u.Status != model.COMMON_STATUS_DISABLED {
		return errors.New("invalid account status")
	}
	if u.Role != "" && !u.Role.Valid() {
		return errors.New("invalid account role")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		current, counts, err := us.lockAccountMutation(tx, u.Id)
		if err != nil {
			return err
		}
		nextRole, nextStatus := us.Role(current), current.Status
		if u.Role != "" {
			nextRole = u.Role
		}
		if u.Status != 0 {
			nextStatus = u.Status
		}
		if err := us.checkRoleTransition(current, counts, nextRole, nextStatus); err != nil {
			return err
		}
		return write(tx, current)
	})
}

// UpdateStatus writes only the requested availability field. An old UI row must
// not overwrite a newer username, group, role, or authentication configuration.
func (us *UserService) UpdateStatus(id uint, status model.StatusCode) error {
	if id == 0 || (status != model.COMMON_STATUS_ENABLE && status != model.COMMON_STATUS_DISABLED) {
		return errors.New("invalid account status")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		current, counts, err := us.lockAccountMutation(tx, id)
		if err != nil {
			return err
		}
		if err := us.checkRoleTransition(current, counts, us.Role(current), status); err != nil {
			return err
		}
		return tx.Model(current).Update("status", status).Error
	})
}

// UpdatePassword
func (us *UserService) UpdatePassword(u *model.User, password string) error {
	var err error
	u.Password, err = utils.EncryptPassword(password)
	if err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var current model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, u.Id).Error; err != nil {
			return err
		}
		if err := tx.Model(&current).Update("password", u.Password).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", u.Id).Delete(&model.UserToken{}).Error
	})
}

// ChangeCurrentPassword rechecks the verified password snapshot under the
// account lock. Creating a first password requires a recent full login.
func (us *UserService) ChangeCurrentPassword(u *model.User, token, password string) error {
	hash, err := utils.EncryptPassword(password)
	if err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		current, err := lockedAccount(tx, u.Id)
		if err != nil {
			return err
		}
		if current.Password != u.Password {
			return ErrRecentLogin
		}
		if current.Password == "" {
			if err := recentSession(tx, u.Id, token); err != nil {
				return ErrRecentLogin
			}
		}
		if err := tx.Model(current).Update("password", hash).Error; err != nil {
			return err
		}
		return tx.Where("user_id = ?", u.Id).Delete(&model.UserToken{}).Error
	})
}

// Role returns the effective role of u. A missing account, an empty stored
// value or an unknown legacy value is the least privileged role, never admin.
func (us *UserService) Role(u *model.User) model.Role {
	if u == nil || !u.Role.Valid() {
		return model.RoleSelfService
	}
	return u.Role
}

// IsAdmin keeps its native-client, ACL and legacy call-site meaning:
// administrator privilege is exactly the admin role.
func (us *UserService) IsAdmin(u *model.User) bool {
	return us.Role(u) == model.RoleAdmin
}

// HasRole reports whether u's effective role is one of roles. A missing
// account matches nothing, not even the self-service fallback.
func (us *UserService) HasRole(u *model.User, roles ...model.Role) bool {
	if u == nil {
		return false
	}
	role := us.Role(u)
	for _, candidate := range roles {
		if role == candidate {
			return true
		}
	}
	return false
}

// RouteNames
func (us *UserService) RouteNames(u *model.User) []string {
	return model.RouteNamesForRole(us.Role(u))
}

// GroupUsersChecked preserves the existing picker scope and reports database
// failures rather than returning a partially loaded recipient directory.
func (us *UserService) GroupUsersChecked() ([]*model.Group, []*model.User, error) {
	groups, err := AllService.GroupService.ListChecked(1, 999, nil)
	if err != nil {
		return nil, nil, err
	}
	users, err := us.ListChecked(1, 9999, nil)
	if err != nil {
		return nil, nil, err
	}
	return groups.Groups, users.Users, nil
}

// GroupUsersCheckedInScope returns the directory picker limited to valid
// non-global members and groups of the organization scope. Global scope keeps
// the legacy complete directory.
func (us *UserService) GroupUsersCheckedInScope(scope Scope) ([]*model.Group, []*model.User, error) {
	if err := scope.Validate(); err != nil {
		return nil, nil, err
	}
	if scope.Global {
		return us.GroupUsersChecked()
	}
	groups, err := AllService.GroupService.ListCheckedInScope(scope, 1, 999, nil)
	if err != nil {
		return nil, nil, err
	}
	users, err := us.ListCheckedInScope(scope, 1, 9999, nil)
	if err != nil {
		return nil, nil, err
	}
	return groups.Groups, users.Users, nil
}

func (us *UserService) groupUsersForShareLegacy(currentUser *model.User) ([]*model.Group, []*model.User, error) {
	if us.IsAdmin(currentUser) {
		return us.GroupUsersChecked()
	}
	var group model.Group
	err := DB.Where("id = ?", currentUser.GroupId).First(&group).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, err
	}
	groups := make([]*model.Group, 0, 1)
	if group.Id > 0 {
		groups = append(groups, &group)
	}
	if group.Type == model.GroupTypeShare {
		users, err := us.ListChecked(1, 9999, func(tx *gorm.DB) {
			tx.Where("group_id = ?", currentUser.GroupId)
		})
		if err != nil {
			return nil, nil, err
		}
		return groups, users.Users, nil
	}
	return groups, []*model.User{currentUser}, nil
}

func (us *UserService) GroupUsersForShareChecked(currentUser *model.User) ([]*model.Group, []*model.User, error) {
	if currentUser == nil || currentUser.Id == 0 {
		return nil, nil, errors.New("missing current user")
	}
	if !organizationsFeatureEnabled() {
		return us.groupUsersForShareLegacy(currentUser)
	}
	principal, err := ResolveScopedPrincipal(DB, currentUser.Id)
	if err != nil {
		return nil, nil, err
	}
	return us.GroupUsersForShareForPrincipal(principal)
}

// GroupUsersForShareForPrincipal returns the share picker for an already
// resolved request principal without reloading the account or organization.
func (us *UserService) GroupUsersForShareForPrincipal(principal *ScopedPrincipal) ([]*model.Group, []*model.User, error) {
	if !organizationsFeatureEnabled() {
		if principal == nil || principal.User == nil || principal.User.Id == 0 {
			return nil, nil, errors.New("missing current user")
		}
		return us.groupUsersForShareLegacy(principal.User)
	}
	if !validScopedPrincipal(principal) {
		return nil, nil, ErrScopeInvalid
	}
	if us.IsAdmin(principal.User) {
		return us.GroupUsersCheckedInScope(principal.Scope)
	}
	if principal.Scope.Global {
		return us.groupUsersForShareLegacy(principal.User)
	}
	role := us.Role(principal.User)
	if role == model.RoleSelfService && principal.User.OrgRole == model.OrgRoleAdmin {
		return us.GroupUsersCheckedInScope(principal.Scope)
	}
	var group model.Group
	err := scopeSubqueryDB(DB).Where("id = ? AND organization_id = ?",
		principal.User.GroupId, principal.Scope.OrgId).First(&group).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, err
	}
	groups := make([]*model.Group, 0, 1)
	if group.Id > 0 {
		groups = append(groups, &group)
	}
	if group.Type == model.GroupTypeShare {
		users, err := us.ListCheckedInScope(principal.Scope, 1, 9999, func(tx *gorm.DB) {
			tx.Where("group_id = ?", principal.User.GroupId)
		})
		if err != nil {
			return nil, nil, err
		}
		return groups, users.Users, nil
	}
	return groups, []*model.User{principal.User}, nil
}

// InfoByOauthId oauthnameopenId
func (us *UserService) InfoByOauthId(op string, openId string) *model.User {
	ut := AllService.OauthService.UserThirdInfo(op, openId)
	if ut.Id == 0 {
		return nil
	}
	u := us.InfoById(ut.UserId)
	if u.Id == 0 {
		return nil
	}
	return u
}

// ErrOauthEmailLinkRejected rejects an organization-mode OAuth email match
// without leaking account identifiers.
var ErrOauthEmailLinkRejected = errors.New("OAuth account link rejected")

// ErrOauthRegisterFailed is the fixed public failure for unexpected OAuth
// provisioning or linking errors. Underlying causes stay wrapped for
// server-side logging and errors.Is/As classification.
var ErrOauthRegisterFailed = errors.New("OauthRegisterFailed")

type oauthProvisioningError struct {
	cause error
}

func (e *oauthProvisioningError) Error() string        { return ErrOauthRegisterFailed.Error() }
func (e *oauthProvisioningError) Unwrap() error        { return e.cause }
func (e *oauthProvisioningError) Is(target error) bool { return target == ErrOauthRegisterFailed }

// boundOauthProvisioningError keeps documented bounded rejections and
// entitlement errors intact while replacing unexpected internal details with a
// fixed public failure and logging the cause server-side.
func boundOauthProvisioningError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrOauthEmailLinkRejected) {
		return ErrOauthEmailLinkRejected
	}
	if errors.Is(err, ErrOauthRegisterFailed) {
		return err
	}
	if IsEntitlementError(err) ||
		errors.Is(err, ErrOrganizationDisabled) ||
		errors.Is(err, ErrOrgUserUsernameExists) ||
		errors.Is(err, ErrLdapLocalAccountConflict) {
		return err
	}
	logger := global.Logger
	if logger == nil {
		logger = Logger
	}
	if logger != nil {
		logger.Error("OAuth provisioning failed", "error", err)
	}
	return &oauthProvisioningError{cause: err}
}

// OauthPublicErrorMessage returns the bounded public message for an OAuth
// provisioning or linking failure. Expected typed rejections keep their safe
// message; quota rejections expose only the fixed public text without quota
// names or usage/limit values, and all other causes render the fixed
// ErrOauthRegisterFailed text without exposing raw error details.
func OauthPublicErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, ErrOauthEmailLinkRejected):
		return ErrOauthEmailLinkRejected.Error()
	case errors.Is(err, ErrOrgUserUsernameExists):
		return ErrOrgUserUsernameExists.Error()
	case errors.Is(err, ErrOrganizationDisabled):
		return ErrOrganizationDisabled.Error()
	case errors.Is(err, ErrLdapLocalAccountConflict):
		return ErrLdapLocalAccountConflict.Error()
	}
	var ent *EntitlementError
	if errors.As(err, &ent) && IsEntitlementError(err) {
		if ent.EntitlementCode() == EntitlementCodeQuota {
			return "quota exceeded"
		}
		return ent.EntitlementMessage()
	}
	var orgEnt *orgEntitlementError
	if errors.As(err, &orgEnt) && IsEntitlementError(err) {
		return orgEnt.EntitlementMessage()
	}
	return ErrOauthRegisterFailed.Error()
}

// RegisterByOauth
func (us *UserService) RegisterByOauth(oauthUser *model.OauthUser, op string) (error, *model.User) {
	Lock.Lock("registerByOauth")
	defer Lock.UnLock("registerByOauth")
	ut := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId)
	if ut.Id != 0 {
		return nil, us.InfoById(ut.UserId)
	}
	err, oauthType := AllService.OauthService.GetTypeByOp(op)
	if err != nil {
		return boundOauthProvisioningError(err), nil
	}
	if organizationsFeatureEnabled() {
		return us.registerByOauthDefaultOrg(oauthUser, op, oauthType)
	}
	//check if this email has been registered
	email := oauthUser.Email
	// only email is not empty
	if email != "" {
		email = strings.ToLower(email)
		// update email to oauthUser, in case it contain upper case
		oauthUser.Email = email
		// call this, if find user by email, it will update the email to local database
		user, ldapErr := AllService.LdapService.GetUserInfoByEmailLocal(email)
		// If we enable ldap, and the error is not ErrLdapUserNotFound, return the error because we could not sure if the user is not found in ldap
		if !(errors.Is(ldapErr, ErrLdapNotEnabled) || errors.Is(ldapErr, ErrLdapUserNotFound) || ldapErr == nil) {
			return boundOauthProvisioningError(ldapErr), nil
		}
		if user.Id == 0 {
			// this means the user is not found in ldap, maybe ldao is not enabled
			user = us.InfoByEmail(email)
		}
		if user.Id != 0 {
			ut.FromOauthUser(user.Id, oauthUser, oauthType, op)
			if err := DB.Create(ut).Error; err != nil {
				return boundOauthProvisioningError(err), nil
			}
			return nil, user
		}
	}

	// A new SSO account is subject to the users quota; an existing account
	// above still signs in normally. The check and the insert share the quota
	// lock so two concurrent first logins cannot both pass it.
	var user *model.User
	groupID, groupErr := legacyDefaultGroupID(DB)
	if groupErr != nil {
		return boundOauthProvisioningError(groupErr), nil
	}
	err = license().WithQuotas([]string{model.LicenseQuotaUsers}, func() error {
		tx := DB.Begin()
		ut = &model.UserThird{}
		ut.FromOauthUser(0, oauthUser, oauthType, op)
		// The initial username should be formatted
		username := us.formatUsername(oauthUser.Username)
		usernameUnique := us.GenerateUsernameByOauth(username)
		user = &model.User{
			Username: usernameUnique,
			GroupId:  groupID,
		}
		oauthUser.ToUser(user, false)
		if tx.Error != nil {
			return tx.Error
		}
		if err := tx.Create(user).Error; err != nil {
			tx.Rollback()
			return err
		}
		if user.Id == 0 {
			tx.Rollback()
			return ErrOauthRegisterFailed
		}
		ut.UserId = user.Id
		if err := tx.Create(ut).Error; err != nil {
			tx.Rollback()
			return err
		}
		return tx.Commit().Error
	})
	if err != nil {
		return boundOauthProvisioningError(err), nil
	}
	return nil, user
}

func normalizeOauthEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func createOauthUserThird(tx *gorm.DB, userID uint, oauthUser *model.OauthUser, oauthType, op string) error {
	third := &model.UserThird{}
	third.FromOauthUser(userID, oauthUser, oauthType, op)
	return tx.Create(third).Error
}

// canonicalOauthLdapUsername formats and validates the directory username.
func canonicalOauthLdapUsername(ldapUser *LdapUser) (string, bool) {
	if ldapUser == nil {
		return "", false
	}
	return canonicalLdapUsername(ldapUser.Username)
}

// provisionOauthLdapDefaultOrgUser provisions the directory profile and links
// UserThird in one transaction without an LDAP-side username uniqueness check.
func provisionOauthLdapDefaultOrgUser(oauthUser *model.OauthUser, op, oauthType, verifiedEmail string, ldapUser *LdapUser, username string) (*model.User, error) {
	profile := ldapUser.ToUser(nil)
	email := profile.Email
	if strings.TrimSpace(email) == "" {
		email = verifiedEmail
	}
	return ProvisionDefaultOrgUser(DB, DefaultOrgUserProvisionInput{
		Username: username,
		Email:    email,
		Nickname: profile.Nickname,
		Status:   profile.Status,
		AfterCreate: func(tx *gorm.DB, user *model.User) error {
			return createOauthUserThird(tx, user.Id, oauthUser, oauthType, op)
		},
	})
}

// registerByOauthDefaultOrg provisions new OAuth accounts in the lowest-id
// organization. Unverified email is never used for lookup or linking and is not
// stored; a verified directory match provisions its profile.
func (us *UserService) registerByOauthDefaultOrg(oauthUser *model.OauthUser, op, oauthType string) (error, *model.User) {
	email := normalizeOauthEmail(oauthUser.Email)
	verifiedEmail := ""
	if email != "" && oauthUser.VerifiedEmail {
		verifiedEmail = email
	}
	oauthUser.Email = verifiedEmail
	var directoryUser *LdapUser
	if verifiedEmail != "" {
		user, err := AllService.LdapService.GetUserInfoByEmailLdap(verifiedEmail)
		switch {
		case err == nil:
			directoryUser = user
		case errors.Is(err, ErrLdapNotEnabled), errors.Is(err, ErrLdapUserNotFound):
		default:
			return boundOauthProvisioningError(err), nil
		}
		target, err := us.resolveOauthEmailTarget(DB, directoryUser, verifiedEmail)
		if err != nil {
			return boundOauthProvisioningError(err), nil
		}
		if target != nil {
			linked, err := us.linkOauthEmailTarget(oauthUser, op, oauthType, verifiedEmail, directoryUser, target)
			if err != nil {
				return boundOauthProvisioningError(err), nil
			}
			return nil, linked
		}
	}
	if directoryUser != nil {
		username, ok := canonicalOauthLdapUsername(directoryUser)
		if !ok {
			return ErrOauthEmailLinkRejected, nil
		}
		created, err := provisionOauthLdapDefaultOrgUser(oauthUser, op, oauthType, verifiedEmail, directoryUser, username)
		if err != nil {
			return boundOauthProvisioningError(err), nil
		}
		return nil, created
	}
	username := us.formatUsername(oauthUser.Username)
	usernameUnique := us.GenerateUsernameByOauth(username)
	created, err := ProvisionDefaultOrgUser(DB, DefaultOrgUserProvisionInput{
		Username: usernameUnique,
		Email:    verifiedEmail,
		Nickname: oauthUser.Name,
		Avatar:   oauthUser.Picture,
		Status:   model.COMMON_STATUS_ENABLE,
		AfterCreate: func(tx *gorm.DB, user *model.User) error {
			return createOauthUserThird(tx, user.Id, oauthUser, oauthType, op)
		},
	})
	if err != nil {
		return boundOauthProvisioningError(err), nil
	}
	return nil, created
}

// oauthEmailCandidateRows resolves the current LDAP-username and normalized
// email candidates. The username query is indexable and every username match
// is decided by the exact identity matcher in Go.
func oauthEmailCandidateRows(db *gorm.DB, ldapUser *LdapUser, email string) ([]model.User, error) {
	byID := make(map[uint]struct{})
	candidates := make([]model.User, 0, 2)
	add := func(rows []model.User) {
		for i := range rows {
			row := rows[i]
			if row.Id == 0 {
				continue
			}
			if _, ok := byID[row.Id]; ok {
				continue
			}
			byID[row.Id] = struct{}{}
			candidates = append(candidates, row)
		}
	}
	if ldapUser != nil {
		rows, err := findLdapUsernameCandidates(db, newLdapUsernameIdentity(ldapUser.Username), false)
		if err != nil {
			return nil, err
		}
		add(rows)
	}
	var emailRows []model.User
	if err := db.Where("LOWER(email) = ?", email).Order("id asc").Find(&emailRows).Error; err != nil {
		return nil, err
	}
	matchedEmail := emailRows[:0]
	for i := range emailRows {
		if strings.ToLower(emailRows[i].Email) == email {
			matchedEmail = append(matchedEmail, emailRows[i])
		}
	}
	add(matchedEmail)
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Id < candidates[j].Id })
	return candidates, nil
}

func oauthEmailCandidateMatches(user *model.User, id ldapUsernameIdentity, hasLdap bool, email string) bool {
	if user == nil {
		return false
	}
	if hasLdap && id.matchesStrict(user.Username) {
		return true
	}
	return strings.ToLower(user.Email) == email
}

// lockOauthEmailCandidates resolves current candidates read-only, locks those
// rows by primary key in ascending order, then revalidates the locked values
// and current candidate set. No username or LOWER(email) predicate runs under
// FOR UPDATE.
func lockOauthEmailCandidates(tx *gorm.DB, ldapUser *LdapUser, email string) ([]model.User, error) {
	candidates, err := oauthEmailCandidateRows(tx, ldapUser, email)
	if err != nil || len(candidates) == 0 {
		return candidates, err
	}
	ids := make([]uint, len(candidates))
	for i := range candidates {
		ids[i] = candidates[i].Id
	}
	var locked []model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id IN ?", ids).Order("id asc").Find(&locked).Error; err != nil {
		return nil, err
	}
	if len(locked) != len(ids) {
		return nil, nil
	}
	id := ldapUsernameIdentity{}
	hasLdap := ldapUser != nil
	if hasLdap {
		id = newLdapUsernameIdentity(ldapUser.Username)
	}
	for i := range locked {
		if !oauthEmailCandidateMatches(&locked[i], id, hasLdap, email) {
			return nil, nil
		}
	}
	current, err := oauthEmailCandidateRows(tx, ldapUser, email)
	if err != nil {
		return nil, err
	}
	if len(current) != len(locked) {
		return nil, nil
	}
	for i := range locked {
		if locked[i].Id != current[i].Id {
			return nil, nil
		}
	}
	return locked, nil
}

// linkOauthEmailTarget locks the default organization and candidate account,
// revalidates exact current resolution and link criteria, rechecks the
// LDAP-mapped candidate's exact identity, stripped-canonical conflict and
// local-password conflict, then refreshes the LDAP profile (when sync applies)
// and inserts UserThird in the same transaction. Any rejection leaves the
// candidate profile and accounts unchanged with no UserThird write.
func (us *UserService) linkOauthEmailTarget(oauthUser *model.OauthUser, op, oauthType, email string, ldapUser *LdapUser, target *model.User) (*model.User, error) {
	var linked *model.User
	err := DB.Transaction(func(tx *gorm.DB) error {
		var org model.Organization
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Order("id asc").First(&org).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrOauthEmailLinkRejected
			}
			return fmt.Errorf("load default organization: %w", err)
		}
		if org.Id == 0 || org.Status != model.OrganizationStatusEnabled {
			return ErrOauthEmailLinkRejected
		}
		candidates, err := lockOauthEmailCandidates(tx, ldapUser, email)
		if err != nil {
			return err
		}
		if len(candidates) != 1 {
			return ErrOauthEmailLinkRejected
		}
		candidate := &candidates[0]
		if target == nil || candidate.Id != target.Id || !linkableDefaultOrgMember(candidate, org.Id) {
			return ErrOauthEmailLinkRejected
		}
		if ldapUser != nil {
			id := newLdapUsernameIdentity(ldapUser.Username)
			if id.matchesStrict(candidate.Username) {
				if err := validateLdapAccountIdentity(tx, candidate, id, true); err != nil {
					switch {
					case errors.Is(err, ErrLdapLocalAccountConflict):
						return ErrLdapLocalAccountConflict
					case errors.Is(err, ErrLdapUsernameConflict), errors.Is(err, ErrLdapAmbiguousAccount),
						errors.Is(err, errLdapIdentityChanged):
						return ErrOauthEmailLinkRejected
					default:
						return err
					}
				}
				if Config.Ldap.User.Sync {
					if err := applyLdapProfileRefresh(tx, candidate, id, ldapUser); err != nil {
						return err
					}
				}
			}
		}
		if err := createOauthUserThird(tx, candidate.Id, oauthUser, oauthType, op); err != nil {
			return err
		}
		linked = candidate
		return nil
	})
	if err != nil {
		return nil, err
	}
	return linked, nil
}

// resolveOauthEmailTarget resolves local email candidates read-only and returns
// the single linkable default-organization member. For an LDAP-mapped
// candidate it validates exact identity, stripped-canonical conflict and
// local-password conflict without writing; profile refresh is applied
// atomically with the UserThird insert by linkOauthEmailTarget.
func (us *UserService) resolveOauthEmailTarget(db *gorm.DB, ldapUser *LdapUser, email string) (*model.User, error) {
	candidates, err := oauthEmailCandidateRows(db, ldapUser, email)
	if err != nil {
		return nil, boundOauthProvisioningError(err)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	if len(candidates) > 1 {
		return nil, ErrOauthEmailLinkRejected
	}
	candidate := &candidates[0]
	var org model.Organization
	if err := db.Order("id asc").First(&org).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrOauthEmailLinkRejected
		}
		return nil, boundOauthProvisioningError(fmt.Errorf("load default organization: %w", err))
	}
	if org.Id == 0 || org.Status != model.OrganizationStatusEnabled ||
		!linkableDefaultOrgMember(candidate, org.Id) {
		return nil, ErrOauthEmailLinkRejected
	}
	if ldapUser != nil {
		id := newLdapUsernameIdentity(ldapUser.Username)
		if id.matchesStrict(candidate.Username) {
			var current model.User
			if err := db.First(&current, candidate.Id).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil, ErrOauthEmailLinkRejected
				}
				return nil, boundOauthProvisioningError(err)
			}
			if err := validateLdapAccountIdentity(db, &current, id, true); err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) ||
					errors.Is(err, errLdapIdentityChanged) ||
					errors.Is(err, ErrLdapAmbiguousAccount) ||
					errors.Is(err, ErrLdapUsernameConflict) {
					return nil, ErrOauthEmailLinkRejected
				}
				return nil, boundOauthProvisioningError(err)
			}
			if !linkableDefaultOrgMember(&current, org.Id) {
				return nil, ErrOauthEmailLinkRejected
			}
			if Config.Ldap.User.Sync {
				current.Username = id.strictTarget()
				current.Email = ldapUser.Email
				current.Nickname = ldapUser.Name()
			}
			return &current, nil
		}
	}
	return candidate, nil
}

func linkableDefaultOrgMember(user *model.User, orgID uint) bool {
	if user == nil || user.Id == 0 || orgID == 0 {
		return false
	}
	if user.OrganizationId != orgID || user.Role != model.RoleSelfService {
		return false
	}
	return validOrganizationRole(user.OrgRole)
}

// GenerateUsernameByOauth
func (us *UserService) GenerateUsernameByOauth(name string) string {
	for us.IsUsernameExists(name) {
		name += strconv.Itoa(rand.Intn(10)) // Append a random digit (0-9)
	}
	return name
}

func (us *UserService) UserThirdsByUserIdChecked(userId uint) ([]*model.UserThird, error) {
	res := make([]*model.UserThird, 0)
	err := DB.Where("user_id = ?", userId).Find(&res).Error
	return res, err
}

func (us *UserService) UserThirdInfo(userId uint, op string) *model.UserThird {
	ut := &model.UserThird{}
	DB.Where("user_id = ? and op = ?", userId, op).First(ut)
	return ut
}

// IsPasswordEmptyById idпјЊ
func (us *UserService) IsPasswordEmptyById(id uint) bool {
	u := &model.User{}
	if DB.Where("id = ?", id).First(u).Error != nil {
		return false
	}
	return u.Password == ""
}

// IsPasswordEmptyByUsername idпјЊ
func (us *UserService) IsPasswordEmptyByUsername(username string) bool {
	u := &model.User{}
	if DB.Where("username = ?", username).First(u).Error != nil {
		return false
	}
	return u.Password == ""
}

// IsPasswordEmptyByUser пјЊ
func (us *UserService) IsPasswordEmptyByUser(u *model.User) bool {
	return us.IsPasswordEmptyById(u.Id)
}

// RegisterChecked preserves the provisioning error so callers can surface
// entitlement rejections instead of collapsing them into a generic failure.
func (us *UserService) RegisterChecked(username string, email string, password string, status model.StatusCode) (*model.User, error) {
	if organizationsFeatureEnabled() {
		if us.IsUsernameExists(username) {
			return nil, ErrUsernameExists
		}
		return ProvisionDefaultOrgUser(DB, DefaultOrgUserProvisionInput{
			Username: us.formatUsername(username),
			Email:    email,
			Password: password,
			Status:   status,
		})
	}
	groupID, err := legacyDefaultGroupID(DB)
	if err != nil {
		return nil, err
	}
	u := &model.User{
		Username: username,
		Email:    email,
		Password: password,
		GroupId:  groupID,
		Status:   status,
	}
	if err := us.Create(u); err != nil {
		return nil, err
	}
	return u, nil
}

// Register , nil
func (us *UserService) Register(username string, email string, password string, status model.StatusCode) *model.User {
	u, err := us.RegisterChecked(username, email, password, status)
	if err != nil {
		return nil
	}
	return u
}

// TokenListChecked reports database failures without exposing token secrets.
func (us *UserService) TokenListChecked(page uint, size uint, f func(tx *gorm.DB)) (*model.UserTokenList, error) {
	res := &model.UserTokenList{UserTokens: []model.UserToken{}}
	res.Page = int64(page)
	res.PageSize = int64(size)
	tx := DB.Model(&model.UserToken{})
	if f != nil {
		f(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, size)).Find(&res.UserTokens).Error; err != nil {
		return res, err
	}
	return res, nil
}

func (us *UserService) TokenInfoById(id uint) *model.UserToken {
	ut := &model.UserToken{}
	DB.Where("id = ?", id).First(ut)
	return ut
}

func (us *UserService) DeleteToken(l *model.UserToken) error {
	return DB.Delete(l).Error
}

// Helper functions, used for formatting username
func (us *UserService) formatUsername(username string) string {
	username = strings.ReplaceAll(username, " ", "")
	username = strings.ToLower(username)
	return username
}

type adminCounts struct {
	total  int
	active int
}

// userRowLockPriority is the shared order for transactions locking multiple
// user rows by primary key: global admins, then organization admins, then all
// other accounts, each ascending by id. lockAccountMutation and organization
// user mutations lock administrative rows before their target.
func userRowLockPriority(role model.Role, orgRole string) int {
	switch {
	case role == model.RoleAdmin:
		return 0
	case role == model.RoleSelfService && orgRole == model.OrgRoleAdmin:
		return 1
	default:
		return 2
	}
}

// lockAccountMutation is shared by deletion, full updates and status changes.
// Lock all administrator rows in the same order before reading the target.
// Count rows in Go rather than applying FOR UPDATE to an aggregate (Postgres).
// SQLite serializes writers using BEGIN IMMEDIATE in the production ORM.
func (us *UserService) lockAccountMutation(tx *gorm.DB, id uint) (*model.User, adminCounts, error) {
	var admins []model.User
	var counts adminCounts
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("role = ?", model.RoleAdmin).Order("id ASC").Find(&admins).Error; err != nil {
		return nil, counts, err
	}
	counts.total = len(admins)
	for _, admin := range admins {
		if admin.Status == model.COMMON_STATUS_ENABLE {
			counts.active++
		}
	}
	var current model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, id).Error; err != nil {
		return nil, counts, err
	}
	return &current, counts, nil
}

// checkRoleTransition keeps at least one administrator able to administer the
// deployment. The stored role, not a caller's stale snapshot, decides whether
// the target is an admin; nextRole is the role it would have after the write.
func (us *UserService) checkRoleTransition(current *model.User, counts adminCounts, nextRole model.Role, nextStatus model.StatusCode) error {
	if !us.IsAdmin(current) {
		return nil
	}
	nextAdmin := nextRole.IsAdmin()
	if current.Status == model.COMMON_STATUS_ENABLE &&
		(!nextAdmin || nextStatus != model.COMMON_STATUS_ENABLE) && counts.active <= 1 {
		return errors.New("The last active admin user cannot be disabled, demoted or deleted")
	}
	// Also preserve the existing protection for the last administrator role
	// in a legacy database that already has no enabled administrator.
	if !nextAdmin && counts.total <= 1 {
		return errors.New("The last admin user cannot be demoted or deleted")
	}
	return nil
}

// defaultTokenExpireLifetime is the session lifetime used when app.token-expire
// is omitted, matching conf/config.yaml.
const defaultTokenExpireLifetime = 168 * time.Hour

func tokenExpireLifetime() time.Duration {
	if Config == nil || Config.App.TokenExpire <= 0 {
		return defaultTokenExpireLifetime
	}
	return Config.App.TokenExpire
}

// tokenRefreshThreshold is the remaining session lifetime at which a token is
// renewed: one third of the effective lifetime, in seconds.
func tokenRefreshThreshold() int64 {
	return int64(tokenExpireLifetime() / (3 * time.Second))
}

// UserTokenExpireTimestamp token
func (us *UserService) UserTokenExpireTimestamp() int64 {
	return time.Now().Add(tokenExpireLifetime()).Unix()
}

func (us *UserService) RefreshAccessToken(ut *model.UserToken) {
	ut.ExpiredAt = us.UserTokenExpireTimestamp()
	DB.Model(ut).Update("expired_at", ut.ExpiredAt)
}

func (us *UserService) AutoRefreshAccessToken(ut *model.UserToken) {
	if ut == nil {
		return
	}
	if ut.ExpiredAt-time.Now().Unix() < tokenRefreshThreshold() {
		us.RefreshAccessToken(ut)
	}
}

func (us *UserService) BatchDeleteUserToken(ids []uint) error {
	return DB.Where("id in ?", ids).Delete(&model.UserToken{}).Error
}

func (us *UserService) BatchDeleteUserTokenByUser(ids []uint, userId uint) error {
	return DB.Where("id in ? AND user_id = ?", ids, userId).Delete(&model.UserToken{}).Error
}

func (us *UserService) VerifyJWT(token string) (uint, error) {
	return Jwt.ParseToken(token)
}

// IsUsernameExists , it will check the internal database and LDAP(if enabled)
func (us *UserService) IsUsernameExists(username string) bool {
	return us.IsUsernameExistsLocal(username) || AllService.LdapService.IsUsernameExists(username)
}

func (us *UserService) IsUsernameExistsLocal(username string) bool {
	u := &model.User{}
	DB.Where("username = ?", username).First(u)
	return u.Id != 0
}
