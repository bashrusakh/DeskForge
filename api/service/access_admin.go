package service

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// AccessPolicyInitUnavailableMessage is the fixed startup message when the
// HBBS MUST_LOGIN value cannot be read. The policy stays uninitialized, which
// the evaluator treats as fail-closed for unassigned devices, and the next
// sync tick retries.
const AccessPolicyInitUnavailableMessage = "access policy initialization: HBBS MUST_LOGIN unavailable; unassigned access stays fail-closed until the next retry"

// Access administration error classes. Their texts never contain a stored
// value.
var (
	// ErrAccessPolicyModeInvalid rejects an unassigned mode outside the
	// stored vocabulary.
	ErrAccessPolicyModeInvalid = errors.New("access policy: invalid unassigned mode")
	// ErrAccessPolicyUpdateConflict means a concurrent writer kept changing
	// the singleton policy between the read and the guarded update, so this
	// request applied nothing (and wrote no audit entry).
	ErrAccessPolicyUpdateConflict = errors.New("access policy: concurrent update conflict")
	// ErrAccessUserGroupRuleExists rejects a duplicate directional rule.
	ErrAccessUserGroupRuleExists = errors.New("access user group rule: already exists")
	// ErrAccessDeviceGroupGrantExists rejects a duplicate grant triple.
	ErrAccessDeviceGroupGrantExists = errors.New("access device group grant: already exists")
	// ErrAccessGranteeTypeInvalid rejects a grantee type other than user or
	// group.
	ErrAccessGranteeTypeInvalid = errors.New("access device group grant: invalid grantee type")
	// ErrAccessRuleOrganizationInvalid rejects a flag-on user group rule whose
	// two groups are not in the same organization > 0.
	ErrAccessRuleOrganizationInvalid = errors.New("access user group rule: groups must belong to the same organization")
	// ErrAccessGrantOrganizationInvalid rejects a flag-on device group grant
	// whose device group and grantee are not in the same organization > 0, or
	// whose user grantee is global staff.
	ErrAccessGrantOrganizationInvalid = errors.New("access device group grant: objects must belong to the same organization")
	// ErrMustLoginUnavailable marks a failed live HBBS MUST_LOGIN read. A
	// report is then unavailable, never zero-filled, and policy
	// initialization stays fail-closed for a later retry.
	ErrMustLoginUnavailable = errors.New("HBBS MUST_LOGIN unavailable")
)

// MustLoginUnassignedMode maps the actual HBBS MUST_LOGIN value to the
// unassigned-device mode: Y requires a login (logged_in), N keeps anonymous
// access allowed (any). It never defaults to login-required.
func MustLoginUnassignedMode(mustLogin bool) string {
	if mustLogin {
		return model.AccessUnassignedLoggedIn
	}
	return model.AccessUnassignedAny
}

// EnsureAccessPolicyInitialized initializes the singleton policy row from the
// actual HBBS MUST_LOGIN value when the row is absent or its unassigned mode is
// empty/unknown. A stored valid mode is never overwritten. An HBBS read failure
// leaves the policy exactly as it was (uninitialized stays fail-closed) and
// returns the error so the caller can retry later. changed reports whether a
// row was written.
func EnsureAccessPolicyInitialized(db *gorm.DB, reader MustLoginReader) (changed bool, err error) {
	if db == nil {
		return false, errors.New("access policy initialization: no database")
	}
	var current model.AccessPolicy
	readErr := db.Select("id", "unassigned").Where("id = ?", model.AccessPolicyID).First(&current).Error
	if readErr != nil && !errors.Is(readErr, gorm.ErrRecordNotFound) {
		return false, readErr
	}
	if readErr == nil && model.AccessUnassignedModeValid(current.Unassigned) {
		return false, nil
	}
	if reader == nil {
		return false, errors.New("access policy initialization: no MUST_LOGIN reader")
	}
	mustLogin, err := reader.MustLogin()
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrMustLoginUnavailable, err)
	}
	mode := MustLoginUnassignedMode(mustLogin)
	err = db.Transaction(func(tx *gorm.DB) error {
		var row model.AccessPolicy
		err := tx.Where("id = ?", model.AccessPolicyID).First(&row).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			if err := tx.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: mode}).Error; err != nil {
				return err
			}
			changed = true
			return nil
		case err != nil:
			return err
		}
		// Re-check inside the transaction: a concurrent initializer may have
		// written a valid mode after the read above.
		if model.AccessUnassignedModeValid(row.Unassigned) {
			return nil
		}
		if err := tx.Model(&model.AccessPolicy{}).
			Where("id = ?", model.AccessPolicyID).
			Update("unassigned", mode).Error; err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// AccessPolicyView is the administrative projection of the singleton policy.
type AccessPolicyView struct {
	// Unassigned is the stored mode, empty when the row is absent.
	Unassigned string `json:"unassigned"`
	// SwitchBypass is read-only here: it stays disabled by decision.
	SwitchBypass bool `json:"switch_bypass"`
	// RequireDeployment gates only new registrations on a consumed device
	// deployment; enabling it does not cancel existing registrations.
	RequireDeployment bool `json:"require_deployment"`
	// Configured is false while Unassigned is empty or unknown, which the
	// evaluator treats as fail-closed.
	Configured bool `json:"configured"`
}

// Policy returns the singleton policy view.
func (as *AccessService) Policy() (AccessPolicyView, error) {
	var view AccessPolicyView
	var policy model.AccessPolicy
	err := DB.Select("id", "unassigned", "switch_bypass", "require_deployment").
		Where("id = ?", model.AccessPolicyID).First(&policy).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return view, nil
	}
	if err != nil {
		return view, err
	}
	view.Unassigned = policy.Unassigned
	view.SwitchBypass = policy.SwitchBypass
	view.RequireDeployment = policy.RequireDeployment
	view.Configured = model.AccessUnassignedModeValid(policy.Unassigned)
	return view, nil
}

// UpdateUnassigned sets only the unassigned mode of the singleton policy.
// It is UpdatePolicy without a deployment flag change.
func (as *AccessService) UpdateUnassigned(mode string, operator *model.User) error {
	return as.UpdatePolicy(mode, nil, operator)
}

// ResetUnassignedToMustLogin re-derives the unassigned mode from the CURRENT
// HBBS MUST_LOGIN value (Y -> logged_in, N -> any) and stores it through
// UpdatePolicy, so the reset is audited like any other policy mutation. It is
// the explicit reset-to-inheritance path; startup initialization stays
// one-way and never overwrites a stored valid mode. An unreadable MUST_LOGIN
// writes nothing and reports ErrMustLoginUnavailable. The resulting mode is
// returned.
func (as *AccessService) ResetUnassignedToMustLogin(operator *model.User) (string, error) {
	mustLogin, err := as.mustLoginReader().MustLogin()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrMustLoginUnavailable, err)
	}
	mode := MustLoginUnassignedMode(mustLogin)
	if err := as.UpdatePolicy(mode, nil, operator); err != nil {
		return "", err
	}
	return mode, nil
}

// accessPolicyUpdateAttempts bounds the read-check-write retries of one policy
// update when a concurrent writer changes the singleton in between.
const accessPolicyUpdateAttempts = 3

// UpdatePolicy sets the unassigned mode and, when requireDeployment is not
// nil, the device deployment gate. One access_policy_update audit entry is
// recorded in the same transaction with the old->new context of every changed
// field. SwitchBypass is never written. A request storing the current values is
// an idempotent success without a second audit entry.
//
// The read-modify-write is guarded, not blind: the UPDATE repeats the exact
// values the decision was based on, so a concurrent update cannot make this
// request audit a transition from a stale old value. A lost guard re-reads and
// re-checks; if the requested state is already stored (the winner's own audit
// entry records it) this request succeeds without a second entry, otherwise it
// retries with the current values and finally reports
// ErrAccessPolicyUpdateConflict.
func (as *AccessService) UpdatePolicy(mode string, requireDeployment *bool, operator *model.User) error {
	if !model.AccessUnassignedModeValid(mode) {
		return ErrAccessPolicyModeInvalid
	}
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		for attempt := 0; attempt < accessPolicyUpdateAttempts; attempt++ {
			var policy model.AccessPolicy
			found := true
			err := tx.Where("id = ?", model.AccessPolicyID).First(&policy).Error
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				found = false
			case err != nil:
				return err
			}
			nextRequire := policy.RequireDeployment
			if requireDeployment != nil {
				nextRequire = *requireDeployment
			}
			if found && policy.Unassigned == mode && policy.RequireDeployment == nextRequire {
				return nil
			}
			if !found {
				err := tx.Create(&model.AccessPolicy{
					Id: model.AccessPolicyID, Unassigned: mode, RequireDeployment: nextRequire,
				}).Error
				if err != nil {
					if isDuplicateKeyError(err) {
						// Another writer created the singleton first; re-read
						// and re-check instead of reporting its value as ours.
						continue
					}
					return err
				}
				return recordServerAudit(tx, accessPolicyAuditEntry(
					operator, "", mode, false, nextRequire,
				))
			}
			updates := map[string]any{}
			if policy.Unassigned != mode {
				updates["unassigned"] = mode
			}
			if policy.RequireDeployment != nextRequire {
				updates["require_deployment"] = nextRequire
			}
			if len(updates) == 0 {
				return nil
			}
			res := tx.Model(&model.AccessPolicy{}).
				Where(
					"id = ? AND unassigned = ? AND require_deployment = ?",
					model.AccessPolicyID, policy.Unassigned, policy.RequireDeployment,
				).
				Updates(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				// A concurrent update won between our read and this write.
				// Re-check on the next attempt: never audit from the stale row.
				continue
			}
			return recordServerAudit(tx, accessPolicyAuditEntry(
				operator, policy.Unassigned, mode, policy.RequireDeployment, nextRequire,
			))
		}
		return ErrAccessPolicyUpdateConflict
	})
	if outcome.txErr == nil {
		return nil
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && accessMutationRejected(outcome.closureErr) {
		return outcome.closureErr
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			Operator: operator,
			Action:   model.ServerAuditActionAccessPolicyUpdate,
			ObjectId: strconv.FormatUint(uint64(model.AccessPolicyID), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return outcome.txErr
}

// accessPolicyAuditEntry is the success entry of one policy update. previous
// and previousRequire are the stored values before the update (the zero values
// when the row did not exist); only fields that actually changed are named.
func accessPolicyAuditEntry(operator *model.User, previous, mode string, previousRequire, require bool) ServerAuditEntry {
	entry := ServerAuditEntry{
		Operator: operator,
		Action:   model.ServerAuditActionAccessPolicyUpdate,
		ObjectId: strconv.FormatUint(uint64(model.AccessPolicyID), 10),
		Result:   model.ServerAuditResultSuccess,
	}
	if previous != mode {
		entry.Context.Transition("unassigned", previous, mode)
	}
	if previousRequire != require {
		entry.Context.Transition("require_deployment",
			strconv.FormatBool(previousRequire), strconv.FormatBool(require))
	}
	return entry
}

// accessMutationRejected reports whether err is a request rejection decided
// before any row was written. Such a request has no mutation to audit.
func accessMutationRejected(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound) ||
		errors.Is(err, ErrAccessPolicyModeInvalid) ||
		errors.Is(err, ErrAccessPolicyUpdateConflict) ||
		errors.Is(err, ErrAccessUserGroupRuleExists) ||
		errors.Is(err, ErrAccessDeviceGroupGrantExists) ||
		errors.Is(err, ErrAccessGranteeTypeInvalid) ||
		errors.Is(err, ErrAccessRuleOrganizationInvalid) ||
		errors.Is(err, ErrAccessGrantOrganizationInvalid)
}

// Access list page bounds. The lists share the report's hard cap; a request
// without a page size keeps the pagination default.
const accessListDefaultPageSize uint = 10

// normalizeAccessPage returns the page and size a query will actually use, so
// a response echoes the effective values instead of the raw request: page 0
// means page 1 (Paginate's rule), and the size is bounded like the report.
func normalizeAccessPage(page, pageSize, defaultPageSize uint) (uint, uint) {
	if page == 0 {
		page = 1
	}
	if pageSize == 0 {
		pageSize = defaultPageSize
	}
	if pageSize > AccessReportMaxPageSize {
		pageSize = AccessReportMaxPageSize
	}
	return page, pageSize
}

// ListUserGroupRules returns one page of directional group rules, optionally
// filtered by either direction endpoint.
func (as *AccessService) ListUserGroupRules(page, pageSize uint, fromGroupId, toGroupId uint) (*model.UserGroupRuleList, error) {
	res := &model.UserGroupRuleList{UserGroupRules: []*model.UserGroupRule{}}
	page, pageSize = normalizeAccessPage(page, pageSize, accessListDefaultPageSize)
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.UserGroupRule{})
	if fromGroupId > 0 {
		tx = tx.Where("from_group_id = ?", fromGroupId)
	}
	if toGroupId > 0 {
		tx = tx.Where("to_group_id = ?", toGroupId)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Order("id asc").Scopes(Paginate(page, pageSize)).Find(&res.UserGroupRules).Error; err != nil {
		return res, err
	}
	return res, nil
}

// CreateUserGroupRule creates one directional group rule after checking that
// both groups exist and the pair is unique, and records one
// user_group_rule_create audit entry in the same transaction. A self pair is
// allowed: it is the intra-group rule. While organizations are enabled both
// groups must belong to the same organization > 0; legacy cross-organization
// and organization-0 rows stay stored but are inert for tenant evaluation.
func (as *AccessService) CreateUserGroupRule(fromGroupId, toGroupId uint, operator *model.User) (*model.UserGroupRule, error) {
	if fromGroupId == 0 || toGroupId == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var rule model.UserGroupRule
	var orgID uint
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		groupOrgs, err := loadUserGroupOrganizations(tx, fromGroupId, toGroupId)
		if err != nil {
			return err
		}
		fromOrg, toOrg := groupOrgs[fromGroupId], groupOrgs[toGroupId]
		if fromOrg > 0 && fromOrg == toOrg {
			orgID = fromOrg
		}
		if organizationsFeatureEnabled() && (fromOrg == 0 || fromOrg != toOrg) {
			return ErrAccessRuleOrganizationInvalid
		}
		// Hold the organization lock until commit so concurrent organization or
		// group deletion cannot remove the groups after validation. The probe
		// above may be a stale snapshot on MySQL REPEATABLE READ, so re-read
		// under the lock with a locking (current) read before writing.
		if organizationsFeatureEnabled() && orgID > 0 {
			if _, err := LockOrganizationForUpdate(tx, orgID); err != nil {
				return err
			}
			groupOrgs, err = loadUserGroupOrganizationsForShare(tx, fromGroupId, toGroupId)
			if err != nil {
				return err
			}
			fromOrg, toOrg = groupOrgs[fromGroupId], groupOrgs[toGroupId]
			if fromOrg != orgID || toOrg != orgID {
				return ErrAccessRuleOrganizationInvalid
			}
		}
		var count int64
		if err := tx.Model(&model.UserGroupRule{}).
			Where("from_group_id = ? AND to_group_id = ?", fromGroupId, toGroupId).
			Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrAccessUserGroupRuleExists
		}
		rule = model.UserGroupRule{FromGroupId: fromGroupId, ToGroupId: toGroupId}
		if err := tx.Create(&rule).Error; err != nil {
			// The unique index catches a stale snapshot count race.
			if isDuplicateKeyError(err) {
				return ErrAccessUserGroupRuleExists
			}
			return err
		}
		entry := ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionUserGroupRuleCreate,
			ObjectId:       strconv.FormatUint(uint64(rule.Id), 10),
			Result:         model.ServerAuditResultSuccess,
		}
		entry.Context.Count("from_group_id", int64(fromGroupId))
		entry.Context.Count("to_group_id", int64(toGroupId))
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return &rule, nil
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && accessMutationRejected(outcome.closureErr) {
		return nil, outcome.closureErr
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionUserGroupRuleCreate,
		},
		outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return nil, outcome.txErr
}

// DeleteUserGroupRule deletes one rule and records one
// user_group_rule_delete audit entry in the same transaction. Deletion stays
// allowed for legacy cross-organization and organization-0 rows; their audit
// organization_id is 0.
func (as *AccessService) DeleteUserGroupRule(id uint, operator *model.User) error {
	if id == 0 {
		return gorm.ErrRecordNotFound
	}
	var rule model.UserGroupRule
	var orgID uint
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		// Current-read lock; RowsAffected also covers engines without row locks.
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where("id = ?", id).First(&rule).Error; err != nil {
			return err
		}
		org, orgErr := commonUserGroupOrganization(tx, rule.FromGroupId, rule.ToGroupId)
		if orgErr != nil {
			return orgErr
		}
		orgID = org
		res := tx.Delete(&rule)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		entry := ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionUserGroupRuleDelete,
			ObjectId:       strconv.FormatUint(uint64(rule.Id), 10),
			Result:         model.ServerAuditResultSuccess,
		}
		entry.Context.Count("from_group_id", int64(rule.FromGroupId))
		entry.Context.Count("to_group_id", int64(rule.ToGroupId))
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && accessMutationRejected(outcome.closureErr) {
		return outcome.closureErr
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionUserGroupRuleDelete,
			ObjectId:       strconv.FormatUint(uint64(id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return outcome.txErr
}

// ListDeviceGroupGrants returns one page of grants, optionally filtered by
// device group, grantee type or grantee id.
func (as *AccessService) ListDeviceGroupGrants(page, pageSize uint, deviceGroupId uint, granteeType string, granteeId uint) (*model.DeviceGroupGrantList, error) {
	res := &model.DeviceGroupGrantList{DeviceGroupGrants: []*model.DeviceGroupGrant{}}
	page, pageSize = normalizeAccessPage(page, pageSize, accessListDefaultPageSize)
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.DeviceGroupGrant{})
	if deviceGroupId > 0 {
		tx = tx.Where("device_group_id = ?", deviceGroupId)
	}
	if granteeType != "" {
		if granteeType != string(model.GranteeTypeUser) && granteeType != string(model.GranteeTypeGroup) {
			return res, ErrAccessGranteeTypeInvalid
		}
		tx = tx.Where("grantee_type = ?", granteeType)
	}
	if granteeId > 0 {
		tx = tx.Where("grantee_id = ?", granteeId)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Order("id asc").Scopes(Paginate(page, pageSize)).Find(&res.DeviceGroupGrants).Error; err != nil {
		return res, err
	}
	return res, nil
}

// CreateDeviceGroupGrant creates one grant after checking that the device
// group and the user or group grantee exist and the triple is unique, and
// records one device_group_grant_create audit entry in the same transaction.
// While organizations are enabled the device group and grantee must belong to
// the same organization > 0, which excludes organization-0/global objects and
// global staff user grantees.
func (as *AccessService) CreateDeviceGroupGrant(deviceGroupId uint, granteeType model.GranteeType, granteeId uint, operator *model.User) (*model.DeviceGroupGrant, error) {
	if deviceGroupId == 0 || granteeId == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if granteeType != model.GranteeTypeUser && granteeType != model.GranteeTypeGroup {
		return nil, ErrAccessGranteeTypeInvalid
	}
	var grant model.DeviceGroupGrant
	var orgID uint
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		deviceGroupOrg, granteeOrg, granteeGlobal, err := loadDeviceGroupGrantOrganizations(
			tx, deviceGroupId, granteeType, granteeId,
		)
		if err != nil {
			return err
		}
		if deviceGroupOrg > 0 && deviceGroupOrg == granteeOrg && !granteeGlobal {
			orgID = deviceGroupOrg
		}
		if organizationsFeatureEnabled() &&
			(deviceGroupOrg == 0 || deviceGroupOrg != granteeOrg || granteeGlobal) {
			return ErrAccessGrantOrganizationInvalid
		}
		// Same delete-vs-create serialization as user group rules: re-read
		// every referenced row with a locking current read under the
		// organization lock before writing.
		if organizationsFeatureEnabled() && orgID > 0 {
			if _, err := LockOrganizationForUpdate(tx, orgID); err != nil {
				return err
			}
			deviceGroupOrg, granteeOrg, granteeGlobal, err = loadDeviceGroupGrantOrganizationsForShare(
				tx, deviceGroupId, granteeType, granteeId,
			)
			if err != nil {
				return err
			}
			if deviceGroupOrg != orgID || granteeOrg != orgID || granteeGlobal {
				return ErrAccessGrantOrganizationInvalid
			}
		}
		var count int64
		if err := tx.Model(&model.DeviceGroupGrant{}).
			Where("device_group_id = ? AND grantee_type = ? AND grantee_id = ?", deviceGroupId, granteeType, granteeId).
			Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrAccessDeviceGroupGrantExists
		}
		grant = model.DeviceGroupGrant{
			DeviceGroupId: deviceGroupId, GranteeType: granteeType, GranteeId: granteeId,
		}
		if err := tx.Create(&grant).Error; err != nil {
			// The unique index catches a stale snapshot count race.
			if isDuplicateKeyError(err) {
				return ErrAccessDeviceGroupGrantExists
			}
			return err
		}
		entry := ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupGrantCreate,
			ObjectId:       strconv.FormatUint(uint64(grant.Id), 10),
			Result:         model.ServerAuditResultSuccess,
		}
		entry.Context.Count("device_group_id", int64(deviceGroupId))
		entry.Context.State("grantee_type", string(granteeType))
		entry.Context.Count("grantee_id", int64(granteeId))
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return &grant, nil
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && accessMutationRejected(outcome.closureErr) {
		return nil, outcome.closureErr
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupGrantCreate,
		},
		outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return nil, outcome.txErr
}

// DeleteDeviceGroupGrant deletes one grant and records one
// device_group_grant_delete audit entry in the same transaction. Deletion stays
// allowed for legacy cross-organization and organization-0 rows; their audit
// organization_id is 0.
func (as *AccessService) DeleteDeviceGroupGrant(id uint, operator *model.User) error {
	if id == 0 {
		return gorm.ErrRecordNotFound
	}
	var grant model.DeviceGroupGrant
	var orgID uint
	outcome := serverAuditTransaction(func(tx *gorm.DB) error {
		// Current-read lock; RowsAffected also covers engines without row locks.
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where("id = ?", id).First(&grant).Error; err != nil {
			return err
		}
		org, orgErr := commonDeviceGroupGrantOrganization(
			tx, grant.DeviceGroupId, grant.GranteeType, grant.GranteeId,
		)
		if orgErr != nil {
			return orgErr
		}
		orgID = org
		res := tx.Delete(&grant)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		entry := ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupGrantDelete,
			ObjectId:       strconv.FormatUint(uint64(grant.Id), 10),
			Result:         model.ServerAuditResultSuccess,
		}
		entry.Context.Count("device_group_id", int64(grant.DeviceGroupId))
		entry.Context.State("grantee_type", string(grant.GranteeType))
		entry.Context.Count("grantee_id", int64(grant.GranteeId))
		return recordServerAudit(tx, entry)
	})
	if outcome.txErr == nil {
		return nil
	}
	if outcome.closureRan && !outcome.commitUnconfirmed() && accessMutationRejected(outcome.closureErr) {
		return outcome.closureErr
	}
	recordServerAuditBestEffort(serverAuditFailedEntry(
		ServerAuditEntry{
			OrganizationId: orgID,
			Operator:       operator,
			Action:         model.ServerAuditActionDeviceGroupGrantDelete,
			ObjectId:       strconv.FormatUint(uint64(id), 10),
		},
		outcome, serverAuditFailureReason(outcome.closureErr), false,
	))
	return outcome.txErr
}

// loadUserGroupOrganizations returns each requested user group's organization
// id. A missing group returns gorm.ErrRecordNotFound.
func loadUserGroupOrganizations(tx *gorm.DB, ids ...uint) (map[uint]uint, error) {
	return loadUserGroupOrganizationsWith(tx, false, ids...)
}

// loadUserGroupOrganizationsForShare is the current-read variant used after
// taking the organization lock, so a committed delete cannot hide behind a
// stale repeatable-read snapshot.
func loadUserGroupOrganizationsForShare(tx *gorm.DB, ids ...uint) (map[uint]uint, error) {
	return loadUserGroupOrganizationsWith(tx, true, ids...)
}

func loadUserGroupOrganizationsWith(tx *gorm.DB, share bool, ids ...uint) (map[uint]uint, error) {
	unique := make([]uint, 0, len(ids))
	seen := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		if id == 0 {
			return nil, gorm.ErrRecordNotFound
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	query := tx.Select("id", "organization_id")
	if share {
		query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthShare})
	}
	var groups []model.Group
	if err := query.Where("id IN ?", unique).Find(&groups).Error; err != nil {
		return nil, err
	}
	if len(groups) != len(unique) {
		return nil, gorm.ErrRecordNotFound
	}
	orgs := make(map[uint]uint, len(groups))
	for _, group := range groups {
		orgs[group.Id] = group.OrganizationId
	}
	return orgs, nil
}

// commonUserGroupOrganization returns the shared organization id of a rule's
// two existing user groups when both belong to the same organization > 0;
// organization-0, missing or conflicting rows report 0.
func commonUserGroupOrganization(db *gorm.DB, fromGroupId, toGroupId uint) (uint, error) {
	if fromGroupId == 0 || toGroupId == 0 {
		return 0, nil
	}
	orgs, err := loadUserGroupOrganizations(db, fromGroupId, toGroupId)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	fromOrg, toOrg := orgs[fromGroupId], orgs[toGroupId]
	if fromOrg == 0 || fromOrg != toOrg {
		return 0, nil
	}
	return fromOrg, nil
}

// loadDeviceGroupGrantOrganizations loads the device group organization and
// the grantee organization (plus whether a user grantee is global staff). A
// missing device group or grantee returns gorm.ErrRecordNotFound.
func loadDeviceGroupGrantOrganizations(tx *gorm.DB, deviceGroupId uint, granteeType model.GranteeType, granteeId uint) (deviceGroupOrg, granteeOrg uint, granteeGlobal bool, err error) {
	return loadDeviceGroupGrantOrganizationsWith(tx, false, deviceGroupId, granteeType, granteeId)
}

// loadDeviceGroupGrantOrganizationsForShare is the current-read variant used after taking the organization lock.
func loadDeviceGroupGrantOrganizationsForShare(tx *gorm.DB, deviceGroupId uint, granteeType model.GranteeType, granteeId uint) (deviceGroupOrg, granteeOrg uint, granteeGlobal bool, err error) {
	return loadDeviceGroupGrantOrganizationsWith(tx, true, deviceGroupId, granteeType, granteeId)
}

func loadDeviceGroupGrantOrganizationsWith(tx *gorm.DB, share bool, deviceGroupId uint, granteeType model.GranteeType, granteeId uint) (deviceGroupOrg, granteeOrg uint, granteeGlobal bool, err error) {
	applyLock := func(query *gorm.DB) *gorm.DB {
		if share {
			return query.Clauses(clause.Locking{Strength: clause.LockingStrengthShare})
		}
		return query
	}
	var deviceGroup model.DeviceGroup
	if err = applyLock(tx.Select("id", "organization_id")).
		Where("id = ?", deviceGroupId).First(&deviceGroup).Error; err != nil {
		return 0, 0, false, err
	}
	switch granteeType {
	case model.GranteeTypeUser:
		var grantee model.User
		if err = applyLock(tx.Select("id", "organization_id", "role")).
			Where("id = ?", granteeId).First(&grantee).Error; err != nil {
			return 0, 0, false, err
		}
		return deviceGroup.OrganizationId, grantee.OrganizationId,
			isGlobalStaffRole(effectiveUserRole(&grantee)), nil
	case model.GranteeTypeGroup:
		var grantee model.Group
		if err = applyLock(tx.Select("id", "organization_id")).
			Where("id = ?", granteeId).First(&grantee).Error; err != nil {
			return 0, 0, false, err
		}
		return deviceGroup.OrganizationId, grantee.OrganizationId, false, nil
	default:
		return deviceGroup.OrganizationId, 0, false, nil
	}
}

// commonDeviceGroupGrantOrganization returns the grant's shared organization
// when the device group and grantee belong to the same organization > 0 and a
// user grantee is not global staff; otherwise 0.
func commonDeviceGroupGrantOrganization(db *gorm.DB, deviceGroupId uint, granteeType model.GranteeType, granteeId uint) (uint, error) {
	if deviceGroupId == 0 || granteeId == 0 {
		return 0, nil
	}
	deviceGroupOrg, granteeOrg, granteeGlobal, err := loadDeviceGroupGrantOrganizations(
		db, deviceGroupId, granteeType, granteeId,
	)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if deviceGroupOrg == 0 || deviceGroupOrg != granteeOrg || granteeGlobal {
		return 0, nil
	}
	return deviceGroupOrg, nil
}

// Access report bounds. The unverified list is always paginated with an
// explicit total and a hard page-size cap.
const (
	AccessReportDefaultPageSize uint = 20
	AccessReportMaxPageSize     uint = 100
)

// The before/after consequence of an assigned-unverified device. The stored
// owner is never described as a current permission.
const (
	// AccessUnverifiedBefore is the pre-ACL behavior, explicitly labeled so it
	// cannot read as a current authorization: the login-derived owner could
	// connect.
	AccessUnverifiedBefore = "pre-ACL: login-derived owner could connect"
	// AccessUnverifiedAfter is the current behavior: the stored owner is not
	// a permission until an administrator verifies the assignment.
	AccessUnverifiedAfter = "denied until an administrator reviews and verifies the assignment"
)

// AccessReportCounts are independent matched-device predicates, not a
// partition. AssignedVerified requires a stored owner in the verified state;
// AssignedUnverified is every stored owner the matrix does not verify (the
// unverified legacy state and any inconsistent owner without a verified
// state); GroupAssigned is a device group; Unassigned is no owner, no group
// and no assignment state; HbbsDisabled is a confirmed disabled HBBS status.
type AccessReportCounts struct {
	Total              int64 `json:"total" gorm:"column:total"`
	AssignedVerified   int64 `json:"assigned_verified" gorm:"column:assigned_verified"`
	AssignedUnverified int64 `json:"assigned_unverified" gorm:"column:assigned_unverified"`
	GroupAssigned      int64 `json:"group_assigned" gorm:"column:group_assigned"`
	Unassigned         int64 `json:"unassigned" gorm:"column:unassigned"`
	HbbsDisabled       int64 `json:"hbbs_disabled" gorm:"column:hbbs_disabled"`
}

// AccessUnverifiedDevice is one matched device whose stored owner is not a
// verified assignment. Before/After state the behavior change explicitly.
type AccessUnverifiedDevice struct {
	RowId  uint    `json:"row_id"`
	Id     string  `json:"id"`
	Guid   *string `json:"guid"`
	UserId uint    `json:"user_id"`
	Before string  `json:"before"`
	After  string  `json:"after"`
}

// AccessUnverifiedDeviceList is one bounded page of unverified assignments
// with its explicit total.
type AccessUnverifiedDeviceList struct {
	Devices []AccessUnverifiedDevice `json:"list"`
	model.Pagination
}

// AccessReport is the pre-activation snapshot. It reports the live HBBS
// MUST_LOGIN value and the current (or would-be) unassigned mode, plus the
// device counts and the bounded list of unverified assignments that activation
// leaves denied.
type AccessReport struct {
	// MustLogin is the actual HBBS MUST_LOGIN switch: true is Y.
	MustLogin bool `json:"must_login"`
	// Unassigned is the stored mode, or the mode initialization would write
	// when no valid mode is stored.
	Unassigned string `json:"unassigned"`
	// Configured is whether Unassigned is the stored valid mode.
	Configured bool                       `json:"configured"`
	Counts     AccessReportCounts         `json:"counts"`
	Unverified AccessUnverifiedDeviceList `json:"unverified"`
}

// Report builds the pre-activation report. It requires a live HBBS MUST_LOGIN
// read: an unreachable daemon is an error, never a zero-filled report. The
// unverified list is capped at AccessReportMaxPageSize.
func (as *AccessService) Report(page, pageSize uint) (*AccessReport, error) {
	if DB == nil {
		return nil, errors.New("access report: no database")
	}
	mustLogin, err := as.mustLoginReader().MustLogin()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMustLoginUnavailable, err)
	}
	report := &AccessReport{MustLogin: mustLogin}

	var policy model.AccessPolicy
	policyErr := DB.Select("id", "unassigned").
		Where("id = ?", model.AccessPolicyID).First(&policy).Error
	if policyErr != nil && !errors.Is(policyErr, gorm.ErrRecordNotFound) {
		return nil, policyErr
	}
	if policyErr == nil && model.AccessUnassignedModeValid(policy.Unassigned) {
		report.Unassigned = policy.Unassigned
		report.Configured = true
	} else {
		report.Unassigned = MustLoginUnassignedMode(mustLogin)
	}

	columns := []string{
		"COUNT(*) AS total",
		"COALESCE(SUM(CASE WHEN user_id > 0 AND assignment_state = ? THEN 1 ELSE 0 END), 0) AS assigned_verified",
		"COALESCE(SUM(CASE WHEN user_id > 0 AND assignment_state <> ? THEN 1 ELSE 0 END), 0) AS assigned_unverified",
		"COALESCE(SUM(CASE WHEN group_id > 0 THEN 1 ELSE 0 END), 0) AS group_assigned",
		"COALESCE(SUM(CASE WHEN user_id = 0 AND group_id = 0 AND assignment_state = ? THEN 1 ELSE 0 END), 0) AS unassigned",
		"COALESCE(SUM(CASE WHEN hbbs_status = 1 AND hbbs_status_at > 0 THEN 1 ELSE 0 END), 0) AS hbbs_disabled",
	}
	args := []any{
		model.PeerAssignmentStateVerified,
		model.PeerAssignmentStateVerified,
		model.PeerAssignmentStateNone,
	}
	if err := DB.Model(&model.Peer{}).
		Where("match_state = ?", model.PeerMatchStateMatched).
		Select(strings.Join(columns, ", "), args...).
		Scan(&report.Counts).Error; err != nil {
		return nil, fmt.Errorf("access report: count total: %w", err)
	}

	page, pageSize = normalizeAccessPage(page, pageSize, AccessReportDefaultPageSize)
	list := &report.Unverified
	list.Devices = []AccessUnverifiedDevice{}
	list.Page = int64(page)
	list.PageSize = int64(pageSize)
	list.Total = report.Counts.AssignedUnverified
	tx := DB.Model(&model.Peer{}).
		Where("match_state = ? AND user_id > 0 AND assignment_state <> ?",
			model.PeerMatchStateMatched, model.PeerAssignmentStateVerified)
	var peers []model.Peer
	if err := tx.Select("row_id", "id", "guid", "user_id").Order("row_id asc").
		Scopes(Paginate(page, pageSize)).Find(&peers).Error; err != nil {
		return nil, fmt.Errorf("access report: list unverified assignments: %w", err)
	}
	for _, peer := range peers {
		list.Devices = append(list.Devices, AccessUnverifiedDevice{
			RowId:  peer.RowId,
			Id:     peer.Id,
			Guid:   peer.Guid,
			UserId: peer.UserId,
			Before: AccessUnverifiedBefore,
			After:  AccessUnverifiedAfter,
		})
	}
	return report, nil
}
