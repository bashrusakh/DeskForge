package service

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

// DefaultOrganizationName is the name of the initial organization created on
// fresh installs and on upgrade from pre-313 schemas.
const DefaultOrganizationName = "Default Organization"

// EnsureDefaultOrganization returns the lowest-id organization, inserting the
// default organization without an explicit id when none exists. It works inside
// or outside a transaction and never reuses an explicit org id.
func EnsureDefaultOrganization(db *gorm.DB) (uint, error) {
	if db == nil {
		return 0, errors.New("ensure default organization: database is nil")
	}
	var existing model.Organization
	err := db.Order("id asc").First(&existing).Error
	if err == nil && existing.Id > 0 {
		return existing.Id, nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, fmt.Errorf("query organizations: %w", err)
	}
	created := &model.Organization{
		Name:   DefaultOrganizationName,
		Status: model.OrganizationStatusEnabled,
	}
	if err := db.Create(created).Error; err != nil {
		return 0, fmt.Errorf("create default organization: %w", err)
	}
	if created.Id == 0 {
		return 0, errors.New("create default organization: missing generated id")
	}
	return created.Id, nil
}

// EnsureOrganizationGroups creates the default and share groups owned by orgID
// if they are absent. It is idempotent and never falls back to organization 1.
func EnsureOrganizationGroups(db *gorm.DB, orgID uint) error {
	if db == nil {
		return errors.New("ensure organization groups: database is nil")
	}
	if orgID == 0 {
		return errors.New("ensure organization groups: organization id is required")
	}
	var org model.Organization
	if err := db.First(&org, orgID).Error; err != nil {
		return fmt.Errorf("ensure organization groups: load organization %d: %w", orgID, err)
	}
	for _, spec := range []struct {
		name string
		typ  int
	}{
		{name: "Default Group", typ: model.GroupTypeDefault},
		{name: "Share Group", typ: model.GroupTypeShare},
	} {
		var existing model.Group
		err := db.Where("organization_id = ? AND type = ?", orgID, spec.typ).
			Order("id asc").First(&existing).Error
		if err == nil && existing.Id > 0 {
			continue
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("query %s group for organization %d: %w", spec.name, orgID, err)
		}
		if err := db.Create(&model.Group{
			Name:           spec.name,
			Type:           spec.typ,
			OrganizationId: orgID,
		}).Error; err != nil {
			return fmt.Errorf("create %s group for organization %d: %w", spec.name, orgID, err)
		}
	}
	return nil
}

// Organization CRUD validation errors. Messages are fixed, bounded strings
// that never include submitted values.
var (
	ErrOrganizationIDInvalid        = errors.New("organization id is required")
	ErrOrganizationNameRequired     = errors.New("organization name is required")
	ErrOrganizationNameTooLong      = errors.New("organization name must be at most 128 characters")
	ErrOrganizationSeatLimitInvalid = errors.New("seat_limit must not be negative")
	ErrOrganizationStatusInvalid    = errors.New("organization status must be 0 or 1")
	ErrOrganizationNoUpdate         = errors.New("no organization fields to update")
	ErrOrganizationDeleteEnabled    = errors.New("organization must be disabled before deletion")
	ErrOrganizationDeleteDefault    = errors.New("default organization cannot be deleted")
	ErrOrganizationNotEmpty         = errors.New("organization is not empty")
)

// validateOrganizationMutation checks the trimmed name and seat bound shared
// by create and update without touching the database.
func validateOrganizationMutation(org *model.Organization) error {
	if org == nil {
		return ErrOrganizationNameRequired
	}
	org.Name = strings.TrimSpace(org.Name)
	if org.Name == "" {
		return ErrOrganizationNameRequired
	}
	if utf8.RuneCountInString(org.Name) > 128 {
		return ErrOrganizationNameTooLong
	}
	if org.SeatLimit < 0 {
		return ErrOrganizationSeatLimitInvalid
	}
	return nil
}

// createOrganizationTx inserts one organization and provisions its groups in
// the caller's transaction. New organizations always start enabled and empty.
func createOrganizationTx(tx *gorm.DB, org *model.Organization) error {
	if tx == nil || org == nil {
		return errors.New("create organization: database and organization are required")
	}
	if err := validateOrganizationMutation(org); err != nil {
		return err
	}
	if org.Id != 0 {
		return errors.New("create organization: new organization must not carry an explicit id")
	}
	org.Status = model.OrganizationStatusEnabled
	if err := tx.Create(org).Error; err != nil {
		return fmt.Errorf("insert organization: %w", err)
	}
	if org.Id == 0 {
		return errors.New("insert organization: missing generated id")
	}
	return EnsureOrganizationGroups(tx, org.Id)
}

// CreateOrganization provisions one organization and its default/share groups
// in a single transaction. The organization id comes from the database, and no
// group is ever borrowed from organization 1 or any other organization.
func CreateOrganization(db *gorm.DB, org *model.Organization) (*model.Organization, error) {
	if db == nil || org == nil {
		return nil, errors.New("create organization: database and organization are required")
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return createOrganizationTx(tx, org)
	}); err != nil {
		return nil, err
	}
	return org, nil
}

// ListOrganizationsChecked pages organizations in stable id order.
func ListOrganizationsChecked(db *gorm.DB, page, pageSize uint) (*model.OrganizationList, error) {
	if db == nil {
		return nil, errors.New("organization list: database is nil")
	}
	res := &model.OrganizationList{Organizations: []*model.Organization{}}
	res.SetRequest(page, pageSize)
	tx := db.Model(&model.Organization{})
	if err := tx.Count(&res.Total).Error; err != nil {
		return nil, err
	}
	if err := tx.Order("id ASC").Scopes(Paginate(page, pageSize)).Find(&res.Organizations).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// OrganizationByIdInScope loads one organization by id. The organizations
// table is global (there is no organization_id column on itself): a global
// scope addresses any row, while an organization scope addresses only its own
// organization id and returns not-found for every other id.
func OrganizationByIdInScope(db *gorm.DB, scope Scope, id uint) (*model.Organization, error) {
	if db == nil || id == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if !scope.Global && scope.OrgId != id {
		return nil, gorm.ErrRecordNotFound
	}
	var org model.Organization
	if err := db.First(&org, id).Error; err != nil {
		return nil, err
	}
	return &org, nil
}

// OrganizationUpdateInput carries the allowed update fields. Pointers
// distinguish an omitted field from an explicit zero value.
type OrganizationUpdateInput struct {
	Id        uint
	Name      *string
	SeatLimit *int
	Status    *int
}

type organizationRevocationCounts struct {
	sessions      int64
	mfaChallenges int64
	deviceTokens  int64
	deployments   int64
}

func appendOrganizationRevocationAudit(ctx *ServerAuditContext, counts organizationRevocationCounts) {
	if counts.sessions > 0 {
		ctx.Count("revoked_sessions", counts.sessions)
	}
	if counts.mfaChallenges > 0 {
		ctx.Count("revoked_mfa_challenges", counts.mfaChallenges)
	}
	if counts.deviceTokens > 0 {
		ctx.Count("revoked_device_tokens", counts.deviceTokens)
	}
	if counts.deployments > 0 {
		ctx.Count("deleted_deployments", counts.deployments)
	}
}

func organizationAuditContextForUpdate(current *model.Organization, input OrganizationUpdateInput, nextStatus int, revoked organizationRevocationCounts) ServerAuditContext {
	var ctx ServerAuditContext
	if input.Name != nil {
		ctx.Count("name_changed", 1)
	}
	if input.SeatLimit != nil {
		ctx.Ids("seat_limit", uint(current.SeatLimit), uint(*input.SeatLimit))
	}
	oldStatus := organizationStatusName(current.Status)
	newStatus := organizationStatusName(nextStatus)
	if oldStatus != newStatus {
		ctx.Transition("status", oldStatus, newStatus)
	} else {
		ctx.State("status", newStatus)
	}
	appendOrganizationRevocationAudit(&ctx, revoked)
	return ctx
}

// revokeOrganizationResourcesTx revokes every active org-scoped credential and
// pending deployment in the same transaction as an organization disable. User
// sessions and MFA challenges cover organization members (global staff rows are
// excluded, matching the existing disable contract); device API tokens are
// revoked (revoked_at only, never restored) and unconsumed deployments are
// removed while consumed deployments remain as history.
func revokeOrganizationResourcesTx(tx *gorm.DB, orgID uint) (organizationRevocationCounts, error) {
	var counts organizationRevocationCounts
	memberIDs := func() *gorm.DB {
		return tx.Model(&model.User{}).Select("id").
			Where("organization_id = ? AND role NOT IN (?, ?, ?)",
				orgID, model.RoleAdmin, model.RoleOperator, model.RoleAuditor)
	}
	res := tx.Where("user_id IN (?)", memberIDs()).Delete(&model.UserToken{})
	if res.Error != nil {
		return counts, res.Error
	}
	counts.sessions = res.RowsAffected
	res = tx.Where("user_id IN (?)", memberIDs()).Delete(&model.MFAChallenge{})
	if res.Error != nil {
		return counts, res.Error
	}
	counts.mfaChallenges = res.RowsAffected
	res = tx.Model(&model.DeviceApiToken{}).
		Where("organization_id = ? AND revoked_at = 0", orgID).
		Update("revoked_at", deviceTokenNow().Unix())
	if res.Error != nil {
		return counts, res.Error
	}
	counts.deviceTokens = res.RowsAffected
	tokenIDs := tx.Model(&model.DeviceApiToken{}).Select("id").Where("organization_id = ?", orgID)
	res = tx.Where("consumed_at = 0 AND (organization_id = ? OR token_id IN (?))", orgID, tokenIDs).
		Delete(&model.DeviceDeployment{})
	if res.Error != nil {
		return counts, res.Error
	}
	counts.deployments = res.RowsAffected
	return counts, nil
}

// organizationUpdateTransaction is the shared guarded path for organization
// update and disable: one organization UPDATE lock, the mutation, and the
// server-observed audit in the same transaction.
func organizationUpdateTransaction(db *gorm.DB, id uint, fn func(*gorm.DB, *model.Organization) error) (*model.Organization, error) {
	var updated model.Organization
	err := db.Transaction(func(tx *gorm.DB) error {
		current, err := LockOrganizationForUpdate(tx, id)
		if err != nil {
			return err
		}
		if err := fn(tx, current); err != nil {
			return err
		}
		return tx.First(&updated, id).Error
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

// UpdateOrganizationAudited updates allowed fields in one transaction with a
// server-observed audit entry. Disabling revokes organization credentials and
// pending deployments in the same transaction; re-enabling leaves revoked
// tokens/sessions deleted and permits new logins.
func UpdateOrganizationAudited(db *gorm.DB, operator *model.User, input OrganizationUpdateInput) (*model.Organization, error) {
	if db == nil {
		return nil, errors.New("update organization: database is nil")
	}
	if input.Id == 0 {
		return nil, ErrOrganizationIDInvalid
	}
	if input.Name == nil && input.SeatLimit == nil && input.Status == nil {
		return nil, ErrOrganizationNoUpdate
	}
	var trimmedName string
	if input.Name != nil {
		trimmedName = strings.TrimSpace(*input.Name)
		if trimmedName == "" {
			return nil, ErrOrganizationNameRequired
		}
		if utf8.RuneCountInString(trimmedName) > 128 {
			return nil, ErrOrganizationNameTooLong
		}
	}
	if input.SeatLimit != nil && *input.SeatLimit < 0 {
		return nil, ErrOrganizationSeatLimitInvalid
	}
	if input.Status != nil && *input.Status != model.OrganizationStatusEnabled && *input.Status != model.OrganizationStatusDisabled {
		return nil, ErrOrganizationStatusInvalid
	}
	return organizationUpdateTransaction(db, input.Id, func(tx *gorm.DB, current *model.Organization) error {
		updates := map[string]any{}
		nextStatus := current.Status
		if input.Name != nil {
			updates["name"] = trimmedName
		}
		if input.SeatLimit != nil {
			updates["seat_limit"] = *input.SeatLimit
		}
		if input.Status != nil {
			nextStatus = *input.Status
			updates["status"] = nextStatus
		}
		var revoked organizationRevocationCounts
		if nextStatus == model.OrganizationStatusDisabled {
			counts, err := revokeOrganizationResourcesTx(tx, current.Id)
			if err != nil {
				return err
			}
			revoked = counts
		}
		if err := tx.Model(&model.Organization{}).Where("id = ?", current.Id).Updates(updates).Error; err != nil {
			return err
		}
		auditContext := organizationAuditContextForUpdate(current, input, nextStatus, revoked)
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: current.Id,
			Operator:       operator,
			Action:         model.ServerAuditActionOrganizationUpdate,
			ObjectId:       strconv.FormatUint(uint64(current.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        auditContext,
		})
	})
}

// DisableOrganizationAudited disables an organization and revokes its member
// sessions/tokens, MFA challenges, device API tokens and unconsumed deployments
// in one audited transaction. Re-enabling is an explicit global-admin update
// with status 1 and never restores revoked credentials.
func DisableOrganizationAudited(db *gorm.DB, operator *model.User, id uint) (*model.Organization, int64, error) {
	if db == nil {
		return nil, 0, errors.New("disable organization: database is nil")
	}
	if id == 0 {
		return nil, 0, ErrOrganizationIDInvalid
	}
	var revoked organizationRevocationCounts
	updated, err := organizationUpdateTransaction(db, id, func(tx *gorm.DB, current *model.Organization) error {
		counts, err := revokeOrganizationResourcesTx(tx, current.Id)
		if err != nil {
			return err
		}
		revoked = counts
		if err := tx.Model(&model.Organization{}).Where("id = ?", current.Id).
			Updates(map[string]any{"status": model.OrganizationStatusDisabled}).Error; err != nil {
			return err
		}
		var ctx ServerAuditContext
		oldStatus := organizationStatusName(current.Status)
		if oldStatus != "disabled" {
			ctx.Transition("status", oldStatus, "disabled")
		} else {
			ctx.State("status", "disabled")
		}
		ctx.Count("revoked_sessions", revoked.sessions)
		if revoked.mfaChallenges > 0 {
			ctx.Count("revoked_mfa_challenges", revoked.mfaChallenges)
		}
		if revoked.deviceTokens > 0 {
			ctx.Count("revoked_device_tokens", revoked.deviceTokens)
		}
		if revoked.deployments > 0 {
			ctx.Count("deleted_deployments", revoked.deployments)
		}
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: current.Id,
			Operator:       operator,
			Action:         model.ServerAuditActionOrganizationDisable,
			ObjectId:       strconv.FormatUint(uint64(current.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		})
	})
	if err != nil {
		return nil, 0, err
	}
	return updated, revoked.sessions, nil
}

// organizationDeleteNotEmptyTx reports whether the organization still owns any
// user account, peer, device group, device API token or device deployment.
// The user count covers every role and status: a global-staff row left with a
// lingering organization id references the organization just like a member
// row and must block the delete. Counts include every match and revocation
// state as well.
func organizationDeleteNotEmptyTx(tx *gorm.DB, orgID uint) (bool, error) {
	for _, query := range []struct {
		modelValue any
		where      string
		args       []any
	}{
		{&model.User{}, "organization_id = ?", []any{orgID}},
		{&model.Peer{}, "organization_id = ?", []any{orgID}},
		{&model.DeviceGroup{}, "organization_id = ?", []any{orgID}},
		{&model.DeviceApiToken{}, "organization_id = ?", []any{orgID}},
		{&model.DeviceDeployment{}, "organization_id = ?", []any{orgID}},
	} {
		var count int64
		if err := tx.Model(query.modelValue).Where(query.where, query.args...).Count(&count).Error; err != nil {
			return false, err
		}
		if count > 0 {
			return true, nil
		}
	}
	return false, nil
}

// organizationDeleteGroupsTx returns the ids of the organization's two
// provisioned user groups. Any other group count or type set is rejected.
func organizationDeleteGroupsTx(tx *gorm.DB, orgID uint) ([]uint, error) {
	var groups []model.Group
	if err := tx.Where("organization_id = ?", orgID).Order("id asc").Find(&groups).Error; err != nil {
		return nil, err
	}
	if len(groups) != 2 {
		return nil, ErrOrganizationNotEmpty
	}
	groupIDs := make([]uint, 0, len(groups))
	defaultGroups, shareGroups := 0, 0
	for _, group := range groups {
		switch group.Type {
		case model.GroupTypeDefault:
			defaultGroups++
		case model.GroupTypeShare:
			shareGroups++
		}
		groupIDs = append(groupIDs, group.Id)
	}
	if defaultGroups != 1 || shareGroups != 1 {
		return nil, ErrOrganizationNotEmpty
	}
	return groupIDs, nil
}

// DeleteOrganizationAudited permanently deletes one disabled, unused,
// non-default organization in one transaction. Preconditions are verified
// under the organization UPDATE lock, every user row referencing its two
// provisioned user groups is cleared, relation rows referencing those groups
// are removed, and one organization_delete audit entry is recorded with
// organization 0; rejected preconditions change nothing and write no audit row,
// while an audit failure rolls the deletion back. Historic login and audit rows
// keep their original organization id.
func DeleteOrganizationAudited(db *gorm.DB, operator *model.User, id uint) error {
	if db == nil {
		return errors.New("delete organization: database is nil")
	}
	if id == 0 {
		return ErrOrganizationIDInvalid
	}
	return db.Transaction(func(tx *gorm.DB) error {
		current, err := LockOrganizationForUpdate(tx, id)
		if err != nil {
			return err
		}
		if current.Status != model.OrganizationStatusDisabled {
			return ErrOrganizationDeleteEnabled
		}
		var minOrgID uint
		if err := tx.Model(&model.Organization{}).
			Select("COALESCE(MIN(id), 0)").
			Row().Scan(&minOrgID); err != nil {
			return err
		}
		if minOrgID == 0 || minOrgID == current.Id {
			return ErrOrganizationDeleteDefault
		}
		notEmpty, err := organizationDeleteNotEmptyTx(tx, current.Id)
		if err != nil {
			return err
		}
		if notEmpty {
			return ErrOrganizationNotEmpty
		}
		groupIDs, err := organizationDeleteGroupsTx(tx, current.Id)
		if err != nil {
			return err
		}
		res := tx.Model(&model.User{}).Where("group_id IN ?", groupIDs).Update("group_id", 0)
		if res.Error != nil {
			return res.Error
		}
		clearedUsers := res.RowsAffected
		res = tx.Where("from_group_id IN ? OR to_group_id IN ?", groupIDs, groupIDs).
			Delete(&model.UserGroupRule{})
		if res.Error != nil {
			return res.Error
		}
		removedRules := res.RowsAffected
		res = tx.Where("grantee_type = ? AND grantee_id IN ?", model.GranteeTypeGroup, groupIDs).
			Delete(&model.DeviceGroupGrant{})
		if res.Error != nil {
			return res.Error
		}
		removedGrants := res.RowsAffected
		res = tx.Where("id IN ?", groupIDs).Delete(&model.Group{})
		if res.Error != nil {
			return res.Error
		}
		var ctx ServerAuditContext
		ctx.Count("cleared_users", clearedUsers)
		ctx.Count("deleted_groups", res.RowsAffected)
		ctx.Count("removed_rules", removedRules)
		ctx.Count("removed_grants", removedGrants)
		if err := tx.Delete(&model.Organization{}, current.Id).Error; err != nil {
			return err
		}
		return recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: 0,
			Operator:       operator,
			Action:         model.ServerAuditActionOrganizationDelete,
			ObjectId:       strconv.FormatUint(uint64(current.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		})
	})
}

// CreateOrganizationAudited creates an organization with its groups and one
// server-observed audit entry in the same transaction. Validation failures
// write nothing and create no audit row.
func CreateOrganizationAudited(db *gorm.DB, operator *model.User, org *model.Organization) (*model.Organization, error) {
	if db == nil || org == nil {
		return nil, errors.New("create organization: database and organization are required")
	}
	if err := validateOrganizationMutation(org); err != nil {
		return nil, err
	}
	if org.Id != 0 {
		return nil, errors.New("create organization: new organization must not carry an explicit id")
	}
	var created model.Organization
	err := db.Transaction(func(tx *gorm.DB) error {
		created = *org
		if err := createOrganizationTx(tx, &created); err != nil {
			return err
		}
		var ctx ServerAuditContext
		ctx.Count("seat_limit", int64(created.SeatLimit))
		ctx.Transition("status", "", organizationStatusName(created.Status))
		ctx.Count("name_set", 1)
		if err := recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: created.Id,
			Operator:       operator,
			Action:         model.ServerAuditActionOrganizationCreate,
			ObjectId:       strconv.FormatUint(uint64(created.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	*org = created
	return org, nil
}

// DefaultGroupIdFor resolves the default user group of orgID. An unset orgID or
// a missing group is an error: there is no fallback to organization 1.
func DefaultGroupIdFor(db *gorm.DB, orgID uint) (uint, error) {
	if db == nil {
		return 0, errors.New("default group lookup: database is nil")
	}
	if orgID == 0 {
		return 0, errors.New("default group lookup: organization id is required")
	}
	var group model.Group
	err := db.Where("organization_id = ? AND type = ?", orgID, model.GroupTypeDefault).
		Order("id asc").First(&group).Error
	if err != nil {
		return 0, fmt.Errorf("default group for organization %d: %w", orgID, err)
	}
	if group.Id == 0 {
		return 0, fmt.Errorf("default group for organization %d: missing group id", orgID)
	}
	return group.Id, nil
}
