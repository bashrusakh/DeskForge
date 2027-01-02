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

var (
	// ErrUsernameExists preserves the legacy public-registration validation
	// error so the controller can keep its bounded response.
	ErrUsernameExists = errors.New("UsernameExists")
	// ErrInvalidRole preserves the legacy invalid-role validation error.
	ErrInvalidRole = errors.New("InvalidRole")
	// ErrGlobalStaffOrganizationRequired rejects flag-on demotion of an
	// organization-0 global staff account to self-service.
	ErrGlobalStaffOrganizationRequired = errors.New("global staff account must belong to an organization before becoming self-service")
)

// InfoById id
func (us *UserService) InfoById(id uint) *model.User {
	u := &model.User{}
	DB.Where("id = ?", id).First(u)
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
	u := us.localUserForPasswordLogin(username)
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

func (us *UserService) localUserForPasswordLogin(username string) *model.User {
	if organizationsFeatureEnabled() {
		key := CanonicalIdentityKey(username)
		if key == nil {
			return &model.User{}
		}
		var matches []model.User
		if err := DB.Where("username_key = ?", *key).Limit(2).Find(&matches).Error; err != nil || len(matches) != 1 {
			return &model.User{}
		}
		return &matches[0]
	}
	u := &model.User{}
	DB.Where("username = ?", username).First(u)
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
	// A disabled organization invalidates its member sessions only when the
	// organization feature is enabled, preserving default-tenant behavior when
	// it is off. Disabled organizations also take precedence over enrollment
	// requirements.
	disabled, err := organizationDisabledForUser(DB.WithContext(ctx), u)
	if err != nil {
		return &model.User{}, &model.UserToken{}, err
	}
	if disabled {
		return &model.User{}, &model.UserToken{}, nil
	}
	// Block pre-policy sessions and sessions of newly promoted, unenrolled
	// administrators across both web and native API authentication.
	if us.AdminMFAEnrollmentRequired(u) {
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

// ListByIdsChecked distinguishes database errors from an empty user list.
func (us *UserService) ListByIdsChecked(ids []uint) ([]*model.User, error) {
	var res []*model.User
	if err := DB.Where("id in ?", ids).Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// ListByIdsInScope loads organization-member accounts inside scope; global
// staff keep the unrestricted legacy lookup.
func (us *UserService) ListByIdsInScope(scope Scope, ids []uint) ([]*model.User, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return us.ListByIdsChecked(ids)
	}
	var res []*model.User
	if err := DB.Where("id in ? AND organization_id = ? AND role = ?",
		ids, scope.OrgId, model.RoleSelfService).Find(&res).Error; err != nil {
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

// ListByGroupIdInScope pages a group's users restricted to members of the
// actor's organization; global staff retain the legacy group listing.
func (us *UserService) ListByGroupIdInScope(scope Scope, groupId, page, pageSize uint) (*model.UserList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return us.ListByGroupIdChecked(groupId, page, pageSize)
	}
	return us.ListChecked(page, pageSize, func(tx *gorm.DB) {
		tx.Where("group_id = ? AND organization_id = ? AND role = ?",
			groupId, scope.OrgId, model.RoleSelfService)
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

// ListIdAndNameByGroupIdInScope restricts group member identities to the
// actor's organization; global staff retain the legacy listing.
func (us *UserService) ListIdAndNameByGroupIdInScope(scope Scope, groupId uint) ([]*model.User, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if scope.Global {
		return us.ListIdAndNameByGroupIdChecked(groupId)
	}
	var res []*model.User
	if err := DB.Model(&model.User{}).
		Where("group_id = ? AND organization_id = ? AND role = ?",
			groupId, scope.OrgId, model.RoleSelfService).
		Select("id, username").Find(&res).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// CheckUserEnable
func (us *UserService) CheckUserEnable(u *model.User) bool {
	return u.Status == model.COMMON_STATUS_ENABLE
}

// Create creates an account through the legacy path. A self-service account
// created here comes from public registration and has an unconfirmed email;
// global staff roles are administrator-created and keep an eligible email.
func (us *UserService) Create(u *model.User) error {
	emailEligible := u != nil && u.Role != "" && u.Role != model.RoleSelfService
	return us.createUser(u, emailEligible)
}

// CreateAdmin creates an account through the legacy administrator route, so
// its email is an administrator-confirmed target for verified linking.
func (us *UserService) CreateAdmin(u *model.User) error {
	return us.createUser(u, true)
}

func (us *UserService) createUser(u *model.User, emailEligible bool) error {
	if u == nil {
		return errors.New("invalid account")
	}
	// An omitted role is the least privileged account; an explicit unknown
	// role is rejected instead of being silently stored.
	if u.Role == "" {
		u.Role = model.RoleSelfService
	} else if !u.Role.Valid() {
		return ErrInvalidRole
	}
	flagOn := organizationsFeatureEnabled()
	if flagOn {
		if u.Role == model.RoleSelfService {
			return ErrLegacySelfServiceCreate
		}
		if u.OrganizationId != 0 {
			return ErrLegacyOrganizationCreate
		}
	}
	// The initial username should be formatted, and the username should be unique.
	if !flagOn && us.IsUsernameExists(u.Username) {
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
	needsGlobalGuard := needsOrgZeroEligibleEmailGuard(u.OrganizationId, u.Email, emailEligible)
	return withGlobalQuotaMutationWithGlobalGuard(DB, needsGlobalGuard, func(tx *gorm.DB, ent Entitlements) error {
		if u.OrganizationId > 0 {
			org, err := LockOrganizationForUpdate(tx, u.OrganizationId)
			if err != nil {
				return err
			}
			if org.Status != model.OrganizationStatusEnabled {
				return ErrOrganizationDisabled
			}
		}
		if err := checkQuotaUnitsTx(ent, tx, map[string]uint64{model.LicenseQuotaUsers: 1}); err != nil {
			return err
		}
		if err := applyIdentityForCreate(tx, u, emailEligible); err != nil {
			if flagOn && errors.Is(err, ErrOrgUserUsernameExists) {
				return ErrUsernameExists
			}
			return err
		}
		if err := tx.Create(u).Error; err != nil {
			if flagOn && isDuplicateKeyError(err) {
				return ErrUsernameExists
			}
			return err
		}
		return nil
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
	var targetOrgID uint
	var outcome serverAuditTxResult
	for attempt := 0; attempt < 3; attempt++ {
		clearedAssignments = 0
		targetOrgID = 0
		snapshot, snapshotErr := readAccountSnapshot(u.Id)
		needsGlobalGuard := snapshotErr == nil && us.IsAdmin(snapshot)
		orgID := uint(0)
		if snapshotErr == nil {
			orgID = snapshot.OrganizationId
			targetOrgID = orgID
		}
		outcome = serverAuditTransaction(func(tx *gorm.DB) error {
			if snapshotErr != nil {
				return snapshotErr
			}
			globalGuardHeld := false
			if needsGlobalGuard {
				if err := LockMutationGuardGlobal(tx); err != nil {
					return err
				}
				globalGuardHeld = true
			}
			orgGuardHeld := false
			if orgID > 0 {
				if _, err := LockOrganizationForUpdate(tx, orgID); err != nil {
					return err
				}
				orgGuardHeld = true
			}
			current, err := lockAccountTx(tx, u.Id)
			if err != nil {
				return err
			}
			if us.IsAdmin(current) && !globalGuardHeld {
				return errMutationGuardRetry
			}
			if current.OrganizationId > 0 && (!orgGuardHeld || current.OrganizationId != orgID) {
				return errMutationGuardRetry
			}
			var counts adminCounts
			if us.IsAdmin(current) {
				if !globalGuardHeld {
					return errMutationGuardRetry
				}
				counts, err = countGlobalAdminsTx(tx)
				if err != nil {
					return err
				}
			}
			if err := us.checkRoleTransition(current, counts, model.RoleSelfService, current.Status); err != nil {
				return err
			}
			return us.deleteAccountTx(tx, current, operator, &clearedAssignments)
		})
		if outcome.txErr == nil {
			return nil
		}
		if outcome.closureErr != nil && errors.Is(outcome.closureErr, errMutationGuardRetry) {
			continue
		}
		break
	}
	entry := serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: targetOrgID,
			Operator:       operator,
			Action:         model.ServerAuditActionUserDelete,
			ObjectId:       strconv.FormatUint(uint64(u.Id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), accountRollbackVerified(u.Id),
	)
	recordServerAuditBestEffort(entry)
	return outcome.txErr
}

func (us *UserService) deleteAccountTx(tx *gorm.DB, current *model.User, operator *model.User, clearedAssignments *int64) error {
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
		*clearedAssignments = res.RowsAffected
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
	if err := tx.Delete(current).Error; err != nil {
		return err
	}
	if err := tx.Where("user_id = ?", current.Id).Delete(&model.MFAChallenge{}).Error; err != nil {
		return err
	}
	if err := tx.Where("user_id = ?", current.Id).Delete(&model.UserThird{}).Error; err != nil {
		return err
	}
	if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBook{}).Error; err != nil {
		return err
	}
	if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBookCollection{}).Error; err != nil {
		return err
	}
	if err := tx.Where("user_id = ?", current.Id).Delete(&model.AddressBookCollectionRule{}).Error; err != nil {
		return err
	}
	// Device-group grants name the account as grantee; they could never
	// grant access to a deleted account and would otherwise stay dangling.
	if err := tx.Where("grantee_type = ? AND grantee_id = ?", model.GranteeTypeUser, current.Id).
		Delete(&model.DeviceGroupGrant{}).Error; err != nil {
		return err
	}
	var context ServerAuditContext
	context.Count("cleared_assignments", *clearedAssignments)
	return recordServerAudit(tx, ServerAuditEntry{
		OrganizationId: current.OrganizationId,
		Operator:       operator,
		Action:         model.ServerAuditActionUserDelete,
		ObjectId:       strconv.FormatUint(uint64(current.Id), 10),
		Result:         model.ServerAuditResultSuccess,
		Context:        context,
	})
}

// Update
// UpdateProfile обновляет поля профиля, которые пользователь правит сам
// (nickname, email). Self-service edits are an unconfirmed local source, so
// email_link_eligible is cleared and email_key becomes NULL in the same
// transaction.
func (us *UserService) UpdateProfile(id uint, nickname, email string) error {
	if id == 0 {
		return errors.New("invalid account")
	}
	if !organizationsFeatureEnabled() {
		return DB.Transaction(func(tx *gorm.DB) error {
			var current model.User
			if err := tx.Select("id", "organization_id").First(&current, id).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			if err := tx.Model(&current).Updates(map[string]any{"nickname": nickname, "email": email}).Error; err != nil {
				return err
			}
			return writeIdentityKeysTx(tx, &current, current.OrganizationId, nil, email, false)
		})
	}
	for attempt := 0; attempt < 3; attempt++ {
		var snapshot model.User
		if err := DB.Select("id", "organization_id").First(&snapshot, id).Error; err != nil {
			return err
		}
		orgID := snapshot.OrganizationId
		err := DB.Transaction(func(tx *gorm.DB) error {
			if orgID > 0 {
				org, err := LockOrganizationForUpdate(tx, orgID)
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						return ErrOrgContextDenied
					}
					return err
				}
				if org.Status != model.OrganizationStatusEnabled {
					return ErrOrganizationDisabled
				}
			}
			var current model.User
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, id).Error; err != nil {
				return err
			}
			if current.OrganizationId != orgID {
				return errIdentityOrganizationChanged
			}
			if err := checkOrgEmailKeyAvailableTx(tx, orgID, email, current.Id); err != nil {
				if errors.Is(err, ErrOrgUserEmailExists) {
					return ErrEmailAlreadyInUse
				}
				return err
			}
			if err := tx.Model(&current).Updates(map[string]any{"nickname": nickname, "email": email}).Error; err != nil {
				return err
			}
			return writeIdentityKeysTx(tx, &current, orgID, nil, email, false)
		})
		if errors.Is(err, errIdentityOrganizationChanged) {
			continue
		}
		return err
	}
	return errIdentityOrganizationChanged
}

func (us *UserService) Update(u *model.User) error {
	return us.updateAccountWithIdentity(u, false)
}

// updateLdapSyncedAccount keeps the legacy directory sync write contract
// (including role/status fields) while marking the directory-owned email
// eligible for verified linking.
func (us *UserService) updateLdapSyncedAccount(u *model.User) error {
	return us.updateAccountWithIdentity(u, true)
}

func (us *UserService) updateAccountWithIdentity(u *model.User, emailEligible bool) error {
	nextEmailFor := func(current *model.User) (string, bool) {
		nextEmail := current.Email
		if u.Email != "" {
			nextEmail = u.Email
		}
		return nextEmail, emailEligible
	}
	return us.updateAccount(u, nextEmailFor, 0, func(tx *gorm.DB, current *model.User, orgID uint) error {
		// Generic account updates (including LDAP sync) must not overwrite
		// concurrent authentication state or identity columns loaded in an
		// older user snapshot.
		if err := tx.Model(current).
			Omit("MFASecret", "MFARecovery", "MFALastStep", "MFAFailures", "MFABlockedUntil",
				"UsernameKey", "EmailKey", "EmailLinkEligible").
			Updates(u).Error; err != nil {
			if isDuplicateKeyError(err) {
				return ErrOrgUserUsernameExists
			}
			return err
		}
		var usernamePtr *string
		nextEmail := current.Email
		if u.Username != "" {
			username := u.Username
			usernamePtr = &username
		}
		if u.Email != "" {
			nextEmail = u.Email
		}
		return writeIdentityKeysTx(tx, current, orgID, usernamePtr, nextEmail, emailEligible)
	})
}

// UpdateLdapProfile refreshes only directory-owned profile fields; local
// status, role and organization membership stay with the locked workflows.
// On flag-on, canonical username and organization-scoped eligible email
// conflicts are rejected before the transaction commits, keeping the previous
// profile unchanged.
func (us *UserService) UpdateLdapProfile(id uint, username, email, nickname string) error {
	if id == 0 {
		return errors.New("invalid account")
	}
	apply := func(tx *gorm.DB, current *model.User) error {
		if err := tx.Model(current).Updates(&model.User{
			Username: username,
			Email:    email,
			Nickname: nickname,
		}).Error; err != nil {
			if isDuplicateKeyError(err) {
				return ErrOrgUserUsernameExists
			}
			return err
		}
		var usernamePtr *string
		nextEmail := current.Email
		if username != "" {
			usernameCopy := username
			usernamePtr = &usernameCopy
		}
		if email != "" {
			nextEmail = email
		}
		return writeIdentityKeysTx(tx, current, current.OrganizationId, usernamePtr, nextEmail, true)
	}
	if !organizationsFeatureEnabled() {
		return DB.Transaction(func(tx *gorm.DB) error {
			var current model.User
			if err := tx.First(&current, id).Error; err != nil {
				return err
			}
			return apply(tx, &current)
		})
	}
	for attempt := 0; attempt < 3; attempt++ {
		var snapshot model.User
		if err := DB.Select("id", "organization_id", "email").First(&snapshot, id).Error; err != nil {
			return err
		}
		orgID := snapshot.OrganizationId
		snapshotEmail := snapshot.Email
		if email != "" {
			snapshotEmail = email
		}
		needsGlobalGuard := needsOrgZeroEligibleEmailGuard(orgID, snapshotEmail, true)
		err := DB.Transaction(func(tx *gorm.DB) error {
			globalGuardHeld := false
			if needsGlobalGuard {
				if err := LockMutationGuardGlobal(tx); err != nil {
					return err
				}
				globalGuardHeld = true
			}
			if orgID > 0 {
				org, err := LockOrganizationForUpdate(tx, orgID)
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						return ErrOrgContextDenied
					}
					return err
				}
				if org.Status != model.OrganizationStatusEnabled {
					return ErrOrganizationDisabled
				}
			}
			var current model.User
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, id).Error; err != nil {
				return err
			}
			if current.OrganizationId != orgID {
				return errIdentityOrganizationChanged
			}
			currentEmail := current.Email
			if email != "" {
				currentEmail = email
			}
			if !globalGuardHeld && needsOrgZeroEligibleEmailGuard(current.OrganizationId, currentEmail, true) {
				return errMutationGuardRetry
			}
			return apply(tx, &current)
		})
		if errors.Is(err, errIdentityOrganizationChanged) || errors.Is(err, errMutationGuardRetry) {
			continue
		}
		return err
	}
	return errIdentityOrganizationChanged
}

// UpdateAdmin only writes fields accepted by the admin update form.
// Non-nil pointers allow clearing optional metadata without modifying omitted
// fields or the existing generic account/LDAP update contract.
func (us *UserService) UpdateAdmin(u *model.User, email, nickname, remark *string) error {
	nextEmailFor := func(current *model.User) (string, bool) {
		nextEmail := current.Email
		if email != nil {
			nextEmail = *email
		}
		return nextEmail, true
	}
	groupID := uint(0)
	if u != nil {
		groupID = u.GroupId
	}
	return us.updateAccount(u, nextEmailFor, groupID, func(tx *gorm.DB, current *model.User, orgID uint) error {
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
		if err := tx.Model(current).Updates(changes).Error; err != nil {
			if isDuplicateKeyError(err) {
				return ErrOrgUserUsernameExists
			}
			return err
		}
		var usernamePtr *string
		if u.Username != "" {
			username := u.Username
			usernamePtr = &username
		}
		nextEmail := current.Email
		if email != nil {
			nextEmail = *email
		}
		return writeIdentityKeysTx(tx, current, orgID, usernamePtr, nextEmail, true)
	})
}

// Both mutation paths enforce the same locked last-active-admin invariant.
// The global guard is taken when the mutation changes the global administrator
// set or status, or when it writes an eligible email in organization 0. The
// fixed lock order is global guard -> organization UPDATE (source and target
// group organizations, ascending id) -> target group row -> target user row.
// The target group organization is read before the transaction; the locked
// group row revalidates its existence and organization.
func (us *UserService) updateAccount(u *model.User, nextEmailFor func(*model.User) (string, bool), validateGroupID uint, write func(*gorm.DB, *model.User, uint) error) error {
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
	for attempt := 0; attempt < 3; attempt++ {
		snapshot, err := readAccountSnapshot(u.Id)
		if err != nil {
			return err
		}
		groupOrgID, err := readGroupOrganizationForUpdate(validateGroupID)
		if err != nil {
			return err
		}
		nextRole, nextStatus := us.accountNextRoleStatus(snapshot, u)
		destinationOrgID := accountDestinationOrgID(snapshot.OrganizationId, nextRole)
		needsGlobalGuard := us.adminMutationAffectsGlobalInvariant(snapshot, nextRole, nextStatus)
		if !needsGlobalGuard && nextEmailFor != nil {
			nextEmail, emailEligible := nextEmailFor(snapshot)
			needsGlobalGuard = needsOrgZeroEligibleEmailGuard(destinationOrgID, nextEmail, emailEligible)
		}
		orgID := snapshot.OrganizationId
		err = DB.Transaction(func(tx *gorm.DB) error {
			globalGuardHeld := false
			if needsGlobalGuard {
				if err := LockMutationGuardGlobal(tx); err != nil {
					return err
				}
				globalGuardHeld = true
			}
			lockedGroup, groupErr, err := lockAccountUpdateOrganizationsAndGroupTx(tx, orgID, validateGroupID, groupOrgID)
			if err != nil {
				return err
			}
			orgGuardHeld := orgID > 0
			current, err := lockAccountTx(tx, u.Id)
			if err != nil {
				return err
			}
			nextRole, nextStatus = us.accountNextRoleStatus(current, u)
			if !globalGuardHeld && us.adminMutationAffectsGlobalInvariant(current, nextRole, nextStatus) {
				return errMutationGuardRetry
			}
			destinationOrgID = accountDestinationOrgID(current.OrganizationId, nextRole)
			if !globalGuardHeld && nextEmailFor != nil {
				nextEmail, emailEligible := nextEmailFor(current)
				if needsOrgZeroEligibleEmailGuard(destinationOrgID, nextEmail, emailEligible) {
					return errMutationGuardRetry
				}
			}
			if current.OrganizationId > 0 && (!orgGuardHeld || current.OrganizationId != orgID) {
				return errMutationGuardRetry
			}
			var counts adminCounts
			if us.IsAdmin(current) && us.adminMutationAffectsGlobalInvariant(current, nextRole, nextStatus) {
				if !globalGuardHeld {
					return errMutationGuardRetry
				}
				counts, err = countGlobalAdminsTx(tx)
				if err != nil {
					return err
				}
			}
			if organizationsFeatureEnabled() && current.OrganizationId == 0 &&
				isGlobalStaffRole(us.Role(current)) && nextRole == model.RoleSelfService {
				return ErrGlobalStaffOrganizationRequired
			}
			if err := us.checkRoleTransition(current, counts, nextRole, nextStatus); err != nil {
				return err
			}
			if validateGroupID != 0 {
				if groupErr != nil {
					return groupErr
				}
				if lockedGroup == nil {
					return gorm.ErrRecordNotFound
				}
				if organizationsFeatureEnabled() &&
					(!isGlobalStaffRole(us.Role(current)) || !isGlobalStaffRole(nextRole)) &&
					lockedGroup.OrganizationId != current.OrganizationId {
					return ErrOrgUserGroupInvalid
				}
			}
			if err := write(tx, current, destinationOrgID); err != nil {
				return err
			}
			return normalizeAccountOrganizationTx(tx, current.Id, nextRole)
		})
		if errors.Is(err, errMutationGuardRetry) {
			continue
		}
		return err
	}
	return errMutationGuardRetry
}

// readGroupOrganizationForUpdate resolves the target group organization
// outside the account transaction. The transaction locks any returned
// organization and revalidates the group row with a locking current read, so
// no non-locking read precedes organization locking on snapshot-based engines.
func readGroupOrganizationForUpdate(groupID uint) (uint, error) {
	if groupID == 0 {
		return 0, nil
	}
	var group model.Group
	err := DB.Select("id", "organization_id").Where("id = ?", groupID).First(&group).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return group.OrganizationId, nil
}

// lockAccountUpdateOrganizationsAndGroupTx locks the source and target-group
// organizations in ascending id order, then revalidates and locks the target
// group row. A target group validation error is returned separately so the
// caller can preserve existing account invariant error precedence.
func lockAccountUpdateOrganizationsAndGroupTx(tx *gorm.DB, sourceOrgID, validateGroupID, targetGroupOrgID uint) (*model.Group, error, error) {
	var groupErr error
	orgIDs := make([]uint, 0, 2)
	if sourceOrgID > 0 {
		orgIDs = append(orgIDs, sourceOrgID)
	}
	if validateGroupID != 0 && targetGroupOrgID > 0 && targetGroupOrgID != sourceOrgID {
		orgIDs = append(orgIDs, targetGroupOrgID)
	}
	sort.Slice(orgIDs, func(i, j int) bool { return orgIDs[i] < orgIDs[j] })
	for _, orgID := range orgIDs {
		if _, err := LockOrganizationForUpdate(tx, orgID); err != nil {
			if orgID == sourceOrgID {
				return nil, nil, err
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, nil, err
			}
			if organizationsFeatureEnabled() {
				groupErr = gorm.ErrRecordNotFound
			}
		}
	}
	if validateGroupID == 0 || groupErr != nil {
		return nil, groupErr, nil
	}
	var target model.Group
	err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
		Select("id", "organization_id").Where("id = ?", validateGroupID).First(&target).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if target.OrganizationId != targetGroupOrgID {
		return nil, nil, errMutationGuardRetry
	}
	return &target, nil, nil
}

// normalizeAccountOrganizationTx enforces the flag-on membership invariant:
// global staff roles never keep an organization id or organization role. The
// explicit map write persists zero values because struct Updates omit them.
// The caller holds the account lock and, for a previously linked row, the
// organization UPDATE lock; a dangling organization therefore fails before
// this point and is intentionally not repaired here.
func normalizeAccountOrganizationTx(tx *gorm.DB, userID uint, nextRole model.Role) error {
	if !organizationsFeatureEnabled() || !isGlobalStaffRole(nextRole) {
		return nil
	}
	return tx.Model(&model.User{}).Where("id = ?", userID).
		Updates(map[string]any{"organization_id": 0, "org_role": ""}).Error
}

// UpdateStatus writes only the requested availability field. An old UI row must
// not overwrite a newer username, group, role, or authentication configuration.
func (us *UserService) UpdateStatus(id uint, status model.StatusCode) error {
	if id == 0 || (status != model.COMMON_STATUS_ENABLE && status != model.COMMON_STATUS_DISABLED) {
		return errors.New("invalid account status")
	}
	for attempt := 0; attempt < 3; attempt++ {
		snapshot, err := readAccountSnapshot(id)
		if err != nil {
			return err
		}
		nextRole := us.Role(snapshot)
		needsGlobalGuard := us.adminMutationAffectsGlobalInvariant(snapshot, nextRole, status)
		orgID := snapshot.OrganizationId
		err = DB.Transaction(func(tx *gorm.DB) error {
			globalGuardHeld := false
			if needsGlobalGuard {
				if err := LockMutationGuardGlobal(tx); err != nil {
					return err
				}
				globalGuardHeld = true
			}
			orgGuardHeld := false
			if orgID > 0 {
				if _, err := LockOrganizationForUpdate(tx, orgID); err != nil {
					return err
				}
				orgGuardHeld = true
			}
			current, err := lockAccountTx(tx, id)
			if err != nil {
				return err
			}
			currentRole := us.Role(current)
			if !globalGuardHeld && us.adminMutationAffectsGlobalInvariant(current, currentRole, status) {
				return errMutationGuardRetry
			}
			if current.OrganizationId > 0 && (!orgGuardHeld || current.OrganizationId != orgID) {
				return errMutationGuardRetry
			}
			var counts adminCounts
			if us.IsAdmin(current) && us.adminMutationAffectsGlobalInvariant(current, currentRole, status) {
				if !globalGuardHeld {
					return errMutationGuardRetry
				}
				counts, err = countGlobalAdminsTx(tx)
				if err != nil {
					return err
				}
			}
			if err := us.checkRoleTransition(current, counts, currentRole, status); err != nil {
				return err
			}
			return tx.Model(current).Update("status", status).Error
		})
		if errors.Is(err, errMutationGuardRetry) {
			continue
		}
		return err
	}
	return errMutationGuardRetry
}

// UpdatePassword updates the credential without participating in the global
// administrator invariant; an org-owned target is serialized on its
// organization UPDATE row.
func (us *UserService) UpdatePassword(u *model.User, password string) error {
	var err error
	u.Password, err = utils.EncryptPassword(password)
	if err != nil {
		return err
	}
	for attempt := 0; attempt < 3; attempt++ {
		var snapshot model.User
		if err := DB.Select("id", "organization_id").First(&snapshot, u.Id).Error; err != nil {
			return err
		}
		orgID := snapshot.OrganizationId
		err = DB.Transaction(func(tx *gorm.DB) error {
			orgGuardHeld := false
			if orgID > 0 {
				if _, err := LockOrganizationForUpdate(tx, orgID); err != nil {
					return err
				}
				orgGuardHeld = true
			}
			current, err := lockAccountTx(tx, u.Id)
			if err != nil {
				return err
			}
			if current.OrganizationId > 0 && (!orgGuardHeld || current.OrganizationId != orgID) {
				return errMutationGuardRetry
			}
			if err := tx.Model(current).Update("password", u.Password).Error; err != nil {
				return err
			}
			return tx.Where("user_id = ?", u.Id).Delete(&model.UserToken{}).Error
		})
		if errors.Is(err, errMutationGuardRetry) {
			continue
		}
		return err
	}
	return errMutationGuardRetry
}

// ChangeCurrentPassword rechecks the verified password snapshot under the
// account lock. Creating a first password requires a recent full login.
func (us *UserService) ChangeCurrentPassword(u *model.User, token, password string) error {
	hash, err := utils.EncryptPassword(password)
	if err != nil {
		return err
	}
	for attempt := 0; attempt < 3; attempt++ {
		var snapshot model.User
		if err := DB.Select("id", "organization_id").First(&snapshot, u.Id).Error; err != nil {
			return err
		}
		orgID := snapshot.OrganizationId
		err = DB.Transaction(func(tx *gorm.DB) error {
			orgGuardHeld := false
			if orgID > 0 {
				if _, err := LockOrganizationForUpdate(tx, orgID); err != nil {
					return err
				}
				orgGuardHeld = true
			}
			current, err := lockedAccount(tx, u.Id)
			if err != nil {
				return err
			}
			if current.OrganizationId > 0 && (!orgGuardHeld || current.OrganizationId != orgID) {
				return errMutationGuardRetry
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
		if errors.Is(err, errMutationGuardRetry) {
			continue
		}
		return err
	}
	return errMutationGuardRetry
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

// RouteNames returns the admin-console route projection for u, including the
// organization portal routes allowed by the persisted organization role's
// permissions when the organization feature is enabled.
func (us *UserService) RouteNames(u *model.User) []string {
	orgRole := ""
	if u != nil {
		orgRole = u.OrgRole
	}
	return model.RouteNamesForPrincipal(us.Role(u), orgRole, organizationsFeatureEnabled())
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

func (us *UserService) GroupUsersForShareChecked(currentUser *model.User) ([]*model.Group, []*model.User, error) {
	if organizationsFeatureEnabled() {
		scope, err := derivedScopeForActor(currentUser)
		if err != nil {
			return nil, nil, err
		}
		return us.groupUsersForShareInScope(scope, currentUser)
	}
	return us.groupUsersForShareLegacy(currentUser)
}

// GroupUsersForShareInScope returns the share-picker group/user directory
// restricted to the actor's organization; no foreign-org group or user leaks.
func (us *UserService) GroupUsersForShareInScope(scope Scope, currentUser *model.User) ([]*model.Group, []*model.User, error) {
	if err := scope.Validate(); err != nil {
		return nil, nil, err
	}
	return us.groupUsersForShareInScope(scope, currentUser)
}

func (us *UserService) groupUsersForShareInScope(scope Scope, currentUser *model.User) ([]*model.Group, []*model.User, error) {
	if scope.Global {
		return us.groupUsersForShareLegacy(currentUser)
	}
	if currentUser == nil || currentUser.Id == 0 {
		return nil, nil, errors.New("missing current user")
	}
	if currentUser.OrganizationId != scope.OrgId || isGlobalStaffRole(effectiveUserRole(currentUser)) {
		return nil, nil, ErrOrgContextDenied
	}
	if us.IsAdmin(currentUser) || currentUser.OrgRole == model.OrgRoleAdmin {
		groups, err := AllService.GroupService.ListChecked(1, 999, func(tx *gorm.DB) {
			tx.Where("organization_id = ?", scope.OrgId)
		})
		if err != nil {
			return nil, nil, err
		}
		users, err := us.ListChecked(1, 9999, func(tx *gorm.DB) {
			tx.Where("organization_id = ? AND role = ?", scope.OrgId, model.RoleSelfService)
		})
		if err != nil {
			return nil, nil, err
		}
		return groups.Groups, users.Users, nil
	}
	var group model.Group
	err := DB.Where("id = ? AND organization_id = ?", currentUser.GroupId, scope.OrgId).
		First(&group).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, err
	}
	groups := make([]*model.Group, 0, 1)
	if group.Id > 0 {
		groups = append(groups, &group)
	}
	if group.Id > 0 && group.Type == model.GroupTypeShare {
		users, err := us.ListChecked(1, 9999, func(tx *gorm.DB) {
			tx.Where("group_id = ? AND organization_id = ? AND role = ?",
				currentUser.GroupId, scope.OrgId, model.RoleSelfService)
		})
		if err != nil {
			return nil, nil, err
		}
		return groups, users.Users, nil
	}
	return groups, []*model.User{currentUser}, nil
}

func (us *UserService) groupUsersForShareLegacy(currentUser *model.User) ([]*model.Group, []*model.User, error) {
	if currentUser == nil || currentUser.Id == 0 {
		return nil, nil, errors.New("missing current user")
	}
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

// ValidateOauthLinkedUser applies the organizations-enabled provider-binding
// eligibility policy to userID. Flag-on callers use it to fail closed with
// ErrOauthLoginDenied for every ineligible account state without revealing
// which check failed; flag-off flows keep the legacy lookup.
func (us *UserService) ValidateOauthLinkedUser(userID uint) (*model.User, error) {
	return validateOauthLinkedUser(DB, userID)
}

// RegisterByOauth resolves an OAuth login. Flag-on follows the default-org
// decision table under database locks without a process-wide lock; flag-off
// preserves legacy LDAP/global email linking with bounded race retries.
func (us *UserService) RegisterByOauth(oauthUser *model.OauthUser, op string) (error, *model.User) {
	if organizationsFeatureEnabled() {
		if ut := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId); ut.Id != 0 {
			user, err := validateOauthLinkedUser(DB, ut.UserId)
			if err != nil {
				return err, nil
			}
			return nil, user
		}
		err, oauthType := AllService.OauthService.GetTypeByOp(op)
		if err != nil {
			return err, nil
		}
		return us.registerByOauthFlagOn(oauthUser, op, oauthType)
	}
	return us.registerByOauthLegacy(oauthUser, op)
}

func (us *UserService) registerByOauthFlagOn(oauthUser *model.OauthUser, op, oauthType string) (error, *model.User) {
	if oauthUser.Email != "" {
		oauthUser.Email = strings.ToLower(oauthUser.Email)
	}
	emailKey := CanonicalIdentityKey(oauthUser.Email)
	for attempt := 0; attempt < 5; attempt++ {
		if ut := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId); ut.Id != 0 {
			user, err := validateOauthLinkedUser(DB, ut.UserId)
			if err != nil {
				return err, nil
			}
			return nil, user
		}
		defaultOrg, err := defaultOrganization(DB)
		if err != nil {
			return ErrOauthLoginDenied, nil
		}
		if oauthUser.VerifiedEmail {
			var linked *model.User
			needCreate := false
			err := DB.Transaction(func(tx *gorm.DB) error {
				if _, err := LockOrganizationForShare(tx, defaultOrg.Id); err != nil {
					if errors.Is(err, ErrOrgContextDenied) || errors.Is(err, ErrOrganizationDisabled) ||
						errors.Is(err, gorm.ErrRecordNotFound) {
						return ErrOauthLoginDenied
					}
					return err
				}
				candidates, err := oauthEmailLinkCandidatesTx(tx, defaultOrg.Id, emailKey)
				if err != nil {
					return err
				}
				switch len(candidates) {
				case 0:
					needCreate = true
					return nil
				case 1:
					candidate := candidates[0]
					if candidate.Status != model.COMMON_STATUS_ENABLE {
						return ErrOauthLoginDenied
					}
					third := &model.UserThird{}
					third.FromOauthUser(candidate.Id, oauthUser, oauthType, op)
					if err := tx.Create(third).Error; err != nil {
						return err
					}
					linked = &candidate
					return nil
				default:
					return ErrOauthLoginDenied
				}
			})
			if err != nil {
				if isDuplicateKeyError(err) {
					continue
				}
				if errors.Is(err, ErrOauthLoginDenied) {
					return err, nil
				}
				return err, nil
			}
			if linked != nil {
				return nil, linked
			}
			if !needCreate {
				return ErrOauthLoginDenied, nil
			}
		}
		username := us.formatUsername(oauthUser.Username)
		usernameUnique := us.GenerateUsernameByOauth(username)
		created, err := ProvisionDefaultOrgUser(DB, DefaultOrgUserProvisionInput{
			Username:          usernameUnique,
			Email:             oauthUser.Email,
			Nickname:          oauthUser.Name,
			Avatar:            oauthUser.Picture,
			Status:            model.COMMON_STATUS_ENABLE,
			EmailLinkEligible: oauthUser.VerifiedEmail,
			AfterCreate: func(tx *gorm.DB, user *model.User) error {
				third := &model.UserThird{}
				third.FromOauthUser(user.Id, oauthUser, oauthType, op)
				return tx.Create(third).Error
			},
		})
		if err == nil {
			return nil, created
		}
		if errors.Is(err, ErrOrgUserEmailExists) {
			if oauthUser.VerifiedEmail {
				continue
			}
			return err, nil
		}
		if errors.Is(err, ErrOrgUserUsernameExists) || isDuplicateKeyError(err) {
			if ut := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId); ut.Id != 0 {
				user, verifyErr := validateOauthLinkedUser(DB, ut.UserId)
				if verifyErr != nil {
					return verifyErr, nil
				}
				return nil, user
			}
			continue
		}
		return err, nil
	}
	return ErrOauthLoginDenied, nil
}

func (us *UserService) registerByOauthLegacy(oauthUser *model.OauthUser, op string) (error, *model.User) {
	ut := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId)
	if ut.Id != 0 {
		return nil, us.InfoById(ut.UserId)
	}
	err, oauthType := AllService.OauthService.GetTypeByOp(op)
	if err != nil {
		return err, nil
	}
	email := oauthUser.Email
	if email != "" {
		email = strings.ToLower(email)
		oauthUser.Email = email
	}
	for attempt := 0; attempt < 5; attempt++ {
		if existing := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId); existing.Id != 0 {
			return nil, us.InfoById(existing.UserId)
		}
		if email != "" {
			user, ldapErr := AllService.LdapService.GetUserInfoByEmailLocal(email)
			if !(errors.Is(ldapErr, ErrLdapNotEnabled) || errors.Is(ldapErr, ErrLdapUserNotFound) || ldapErr == nil) {
				if isDuplicateKeyError(ldapErr) || errors.Is(ldapErr, ErrOrgUserUsernameExists) {
					continue
				}
				return ldapErr, user
			}
			if user.Id == 0 {
				user = us.InfoByEmail(email)
			}
			if user.Id != 0 {
				linkErr := DB.Transaction(func(tx *gorm.DB) error {
					third := &model.UserThird{}
					third.FromOauthUser(user.Id, oauthUser, oauthType, op)
					if err := tx.Create(third).Error; err != nil {
						return err
					}
					if oauthUser.VerifiedEmail {
						return writeIdentityKeysTx(tx, user, user.OrganizationId, nil, user.Email, true)
					}
					return nil
				})
				if linkErr != nil {
					if isDuplicateKeyError(linkErr) {
						continue
					}
					return linkErr, nil
				}
				return nil, user
			}
		}
		username := us.formatUsername(oauthUser.Username)
		usernameUnique := us.GenerateUsernameByOauth(username)
		user := &model.User{
			Username: usernameUnique,
			GroupId:  AllService.GroupService.DefaultGroupId(),
		}
		oauthUser.ToUser(user, false)
		duplicate := false
		err = withGlobalQuotaMutation(DB, func(tx *gorm.DB, ent Entitlements) error {
			if err := checkQuotaUnitsTx(ent, tx, map[string]uint64{model.LicenseQuotaUsers: 1}); err != nil {
				return err
			}
			if err := applyIdentityForCreate(tx, user, oauthUser.VerifiedEmail); err != nil {
				duplicate = isDuplicateKeyError(err) || errors.Is(err, ErrOrgUserUsernameExists)
				return errors.New("OauthRegisterFailed")
			}
			third := &model.UserThird{}
			third.FromOauthUser(0, oauthUser, oauthType, op)
			if err := tx.Create(user).Error; err != nil || user.Id == 0 {
				duplicate = isDuplicateKeyError(err)
				return errors.New("OauthRegisterFailed")
			}
			third.UserId = user.Id
			if err := tx.Create(third).Error; err != nil {
				duplicate = isDuplicateKeyError(err)
				return err
			}
			return nil
		})
		if err != nil {
			if duplicate {
				if existing := AllService.OauthService.UserThirdInfo(op, oauthUser.OpenId); existing.Id != 0 {
					return nil, us.InfoById(existing.UserId)
				}
				continue
			}
			return err, nil
		}
		return nil, user
	}
	return errors.New("OauthRegisterFailed"), nil
}

// GenerateUsernameByOauth returns an available username. Flag-on checks the
// canonical username key (bounded retries), while flag-off keeps legacy raw
// and LDAP availability checks.
func (us *UserService) GenerateUsernameByOauth(name string) string {
	if organizationsFeatureEnabled() {
		candidate := name
		for attempt := 0; attempt < 32; attempt++ {
			key := CanonicalIdentityKey(candidate)
			if key == nil {
				return candidate
			}
			var count int64
			if err := DB.Model(&model.User{}).Where("username_key = ?", *key).Count(&count).Error; err != nil || count == 0 {
				return candidate
			}
			candidate += strconv.Itoa(rand.Intn(10))
		}
		return candidate
	}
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

// RegistrationAvailable reports whether public self-registration is open.
// Organization mode keeps public registration closed regardless of app.register.
func (us *UserService) RegistrationAvailable() bool {
	if organizationsFeatureEnabled() {
		return false
	}
	if Config != nil {
		return Config.App.Register
	}
	return global.Config.App.Register
}

// RegisterChecked preserves the provisioning error so callers can surface
// entitlement rejections instead of collapsing them into a generic failure.
func (us *UserService) RegisterChecked(username string, email string, password string, status model.StatusCode) (*model.User, error) {
	u := &model.User{
		Username: username,
		Email:    email,
		Password: password,
		GroupId:  AllService.GroupService.DefaultGroupId(),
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

func readAccountSnapshot(id uint) (*model.User, error) {
	var snapshot model.User
	if err := DB.Select("id", "organization_id", "email", "role", "status").First(&snapshot, id).Error; err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func accountDestinationOrgID(orgID uint, role model.Role) uint {
	if organizationsFeatureEnabled() && isGlobalStaffRole(role) {
		return 0
	}
	return orgID
}

func lockAccountTx(tx *gorm.DB, id uint) (*model.User, error) {
	var current model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, id).Error; err != nil {
		return nil, err
	}
	return &current, nil
}

// countGlobalAdminsTx counts global administrators under the global mutation
// guard without enumerating or locking administrator rows.
func countGlobalAdminsTx(tx *gorm.DB) (adminCounts, error) {
	var total, active int64
	if err := tx.Model(&model.User{}).
		Where("role = ?", model.RoleAdmin).Count(&total).Error; err != nil {
		return adminCounts{}, err
	}
	if err := tx.Model(&model.User{}).
		Where("role = ? AND status = ?", model.RoleAdmin, model.COMMON_STATUS_ENABLE).Count(&active).Error; err != nil {
		return adminCounts{}, err
	}
	return adminCounts{total: int(total), active: int(active)}, nil
}

func (us *UserService) accountNextRoleStatus(current, requested *model.User) (model.Role, model.StatusCode) {
	nextRole := us.Role(current)
	if requested.Role != "" {
		nextRole = requested.Role
	}
	nextStatus := current.Status
	if requested.Status != 0 {
		nextStatus = requested.Status
	}
	return nextRole, nextStatus
}

// adminMutationAffectsGlobalInvariant reports whether the mutation changes
// the global administrator set or an administrator's status. Ordinary
// metadata/password updates of an admin do not need the global guard.
func (us *UserService) adminMutationAffectsGlobalInvariant(current *model.User, nextRole model.Role, nextStatus model.StatusCode) bool {
	if us.IsAdmin(current) {
		return nextRole != model.RoleAdmin || nextStatus != current.Status
	}
	return nextRole == model.RoleAdmin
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

// UserTokensByIDsInScope validates that every distinct requested token id
// exists inside scope; any missing or foreign id rejects the whole batch with
// gorm.ErrRecordNotFound before a deletion runs.
func (us *UserService) UserTokensByIDsInScope(scope Scope, ids []uint) ([]model.UserToken, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	unique := make([]uint, 0, len(ids))
	seen := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return []model.UserToken{}, nil
	}
	tx, err := personalScopeQuery(DB.Model(&model.UserToken{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	var rows []model.UserToken
	if err := tx.Where("id IN (?)", unique).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) != len(unique) {
		return nil, gorm.ErrRecordNotFound
	}
	return rows, nil
}

// BatchDeleteUserTokenInScope validates every distinct id inside scope before
// deleting the batch; a flag-on mixed or missing batch changes nothing.
func (us *UserService) BatchDeleteUserTokenInScope(scope Scope, ids []uint) error {
	if _, err := us.UserTokensByIDsInScope(scope, ids); err != nil {
		return err
	}
	tx, err := personalScopeQuery(DB.Model(&model.UserToken{}), scope, "user_id")
	if err != nil {
		return err
	}
	return tx.Where("id IN (?)", ids).Delete(&model.UserToken{}).Error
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
