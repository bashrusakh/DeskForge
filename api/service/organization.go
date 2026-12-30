package service

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

// defaultOrganizationID returns the id of the lowest-id (default) organization,
// or 0 when no organization exists. It never creates an organization.
func defaultOrganizationID(db *gorm.DB) (uint, error) {
	if db == nil {
		return 0, errors.New("default organization lookup: database is nil")
	}
	var org model.Organization
	err := db.Select("id").Order("id asc").First(&org).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("default organization lookup: %w", err)
	}
	return org.Id, nil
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

func organizationAuditContextForUpdate(current *model.Organization, input OrganizationUpdateInput, nextStatus int, revoked int64,
	revokedDeviceTokens int64,
	deletedDeviceDeployments int64,
) ServerAuditContext {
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
	if revoked > 0 {
		ctx.Count("revoked_sessions", revoked)
	}
	if revokedDeviceTokens > 0 {
		ctx.Count("revoked_device_tokens", revokedDeviceTokens)
	}
	if deletedDeviceDeployments > 0 {
		ctx.Count("deleted_device_deployments", deletedDeviceDeployments)
	}
	return ctx
}

// revokeOrganizationDeviceCredentialsTx revokes every active device API token
// of orgID and removes the unconsumed deployment rows of those tokens and of
// the organization itself. It runs inside the caller's disabling transaction so
// a failed audit rolls the cleanup back too. Its token-row update runs before
// member user-row locking in the disable transaction (see
// revokeOrganizationMemberTokens) to preserve the device-token -> user order
// shared with device CLI assignment.
func revokeOrganizationDeviceCredentialsTx(tx *gorm.DB, orgID uint) (int64, int64, error) {
	now := deviceTokenNow().Unix()
	revoked := tx.Model(&model.DeviceApiToken{}).
		Where("organization_id = ? AND revoked_at = 0", orgID).
		Update("revoked_at", now)
	if revoked.Error != nil {
		return 0, 0, revoked.Error
	}
	tokenIDs := scopeSubqueryDB(tx).Model(&model.DeviceApiToken{}).Select("id").
		Where("organization_id = ?", orgID)
	deletedByOrg := tx.Where("consumed_at = 0 AND organization_id = ?", orgID).
		Delete(&model.DeviceDeployment{})
	if deletedByOrg.Error != nil {
		return 0, 0, deletedByOrg.Error
	}
	deletedByToken := tx.Where("consumed_at = 0 AND token_id IN (?)", tokenIDs).
		Delete(&model.DeviceDeployment{})
	if deletedByToken.Error != nil {
		return 0, 0, deletedByToken.Error
	}
	return revoked.RowsAffected, deletedByOrg.RowsAffected + deletedByToken.RowsAffected, nil
}

// organizationMemberTokenDeleteBatchSize bounds member ids per token delete.
const organizationMemberTokenDeleteBatchSize = 500

// revokeOrganizationMemberTokens deletes every session token of the
// organization's non-global member accounts. It runs under the caller's
// organization row lock; it first locks member account rows in the canonical
// user-row order (organization administrators, then remaining members, each
// ascending by id) and then deletes their user tokens. Login locks its user row
// first and reads organization status non-lockingly, so a login holding the row
// finishes and this cleanup deletes its new token, while a login waiting on the
// row then reads the committed disabled organization. Organization disable runs
// this after device-token revocation so the order stays organization row ->
// device token rows -> member user rows, matching CLI token -> user locking.
// Token deletions are issued in bounded id batches of the locked members.
func revokeOrganizationMemberTokens(tx *gorm.DB, orgID uint) (int64, error) {
	// Global role mutations lock every global administrator row in ascending
	// id order before changing a target. Hold that same set first so role
	// transitions cannot move an organization row between the class scans.
	var globalAdmins []model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
		Where("role = ?", model.RoleAdmin).
		Order("id ASC").Find(&globalAdmins).Error; err != nil {
		return 0, err
	}
	// Canonical user-row order: organization administrators, then every other
	// organization-associated row ascending by id. The final organization-wide
	// locking read covers rows whose role changed classes during the scans, so
	// no gap exists between two disjoint predicate scans.
	var orgAdmins []model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
		Where("organization_id = ? AND role = ? AND org_role = ?",
			orgID, model.RoleSelfService, model.OrgRoleAdmin).
		Order("id ASC").Find(&orgAdmins).Error; err != nil {
		return 0, err
	}
	var orgRows []model.User
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "role", "org_role", "organization_id").
		Where("organization_id = ?", orgID).
		Order("id ASC").Find(&orgRows).Error; err != nil {
		return 0, err
	}
	seen := make(map[uint]struct{}, len(orgRows))
	members := make([]model.User, 0, len(orgRows))
	for i := range orgRows {
		row := orgRows[i]
		if _, ok := seen[row.Id]; ok {
			continue
		}
		if !orgMemberInOrg(&row, orgID) {
			continue
		}
		seen[row.Id] = struct{}{}
		members = append(members, row)
	}
	if len(members) == 0 {
		return 0, nil
	}
	sort.Slice(members, func(i, j int) bool {
		left := userRowLockPriority(members[i].Role, members[i].OrgRole)
		right := userRowLockPriority(members[j].Role, members[j].OrgRole)
		if left != right {
			return left < right
		}
		return members[i].Id < members[j].Id
	})
	memberIDs := make([]uint, len(members))
	for i := range members {
		memberIDs[i] = members[i].Id
	}
	var revoked int64
	for start := 0; start < len(memberIDs); start += organizationMemberTokenDeleteBatchSize {
		end := start + organizationMemberTokenDeleteBatchSize
		if end > len(memberIDs) {
			end = len(memberIDs)
		}
		res := tx.Where("user_id IN ?", memberIDs[start:end]).Delete(&model.UserToken{})
		if res.Error != nil {
			return 0, res.Error
		}
		revoked += res.RowsAffected
	}
	return revoked, nil
}

// UpdateOrganizationAudited updates allowed fields in one transaction with a
// server-observed audit entry. Disabling revokes every org member token in the
// same transaction; re-enabling leaves tokens revoked and permits new logins.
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
	var updated model.Organization
	err := db.Transaction(func(tx *gorm.DB) error {
		var current model.Organization
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, input.Id).Error; err != nil {
			return err
		}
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
		var revoked, revokedDeviceTokens, deletedDeviceDeployments int64
		if nextStatus == model.OrganizationStatusDisabled {
			// Lock order: organization row, device token rows, then member
			// account rows in canonical admin-then-member order. Deploy and CLI
			// lock a token row before any deployment or user row, so revoking
			// device credentials first avoids a lock cycle with an in-flight request.
			var err error
			revokedDeviceTokens, deletedDeviceDeployments, err = revokeOrganizationDeviceCredentialsTx(tx, current.Id)
			if err != nil {
				return err
			}
			count, err := revokeOrganizationMemberTokens(tx, current.Id)
			if err != nil {
				return err
			}
			revoked = count
		}
		if err := tx.Model(&model.Organization{}).Where("id = ?", current.Id).Updates(updates).Error; err != nil {
			return err
		}
		auditContext := organizationAuditContextForUpdate(
			&current, input, nextStatus, revoked, revokedDeviceTokens, deletedDeviceDeployments,
		)
		if err := recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: current.Id,
			Operator:       operator,
			Action:         model.ServerAuditActionOrganizationUpdate,
			ObjectId:       strconv.FormatUint(uint64(current.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        auditContext,
		}); err != nil {
			return err
		}
		return tx.First(&updated, current.Id).Error
	})
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

// DisableOrganizationAudited disables an organization and revokes its member
// sessions/tokens in one audited transaction. Re-enabling is an explicit
// global-admin update with status 1.
func DisableOrganizationAudited(db *gorm.DB, operator *model.User, id uint) (*model.Organization, int64, error) {
	if db == nil {
		return nil, 0, errors.New("disable organization: database is nil")
	}
	if id == 0 {
		return nil, 0, ErrOrganizationIDInvalid
	}
	var updated model.Organization
	var revoked int64
	err := db.Transaction(func(tx *gorm.DB) error {
		var current model.Organization
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, id).Error; err != nil {
			return err
		}
		nextStatus := model.OrganizationStatusDisabled
		if err := tx.Model(&model.Organization{}).Where("id = ?", current.Id).
			Updates(map[string]any{"status": nextStatus}).Error; err != nil {
			return err
		}
		// Lock order: organization row, device token rows, then member account
		// rows in canonical admin-then-member order (see revokeOrganizationMemberTokens).
		revokedDeviceTokens, deletedDeviceDeployments, err := revokeOrganizationDeviceCredentialsTx(tx, current.Id)
		if err != nil {
			return err
		}
		count, err := revokeOrganizationMemberTokens(tx, current.Id)
		if err != nil {
			return err
		}
		revoked = count
		var ctx ServerAuditContext
		oldStatus := organizationStatusName(current.Status)
		if oldStatus != "disabled" {
			ctx.Transition("status", oldStatus, "disabled")
		} else {
			ctx.State("status", "disabled")
		}
		ctx.Count("revoked_sessions", revoked)
		if revokedDeviceTokens > 0 {
			ctx.Count("revoked_device_tokens", revokedDeviceTokens)
		}
		if deletedDeviceDeployments > 0 {
			ctx.Count("deleted_device_deployments", deletedDeviceDeployments)
		}
		if err := recordServerAudit(tx, ServerAuditEntry{
			OrganizationId: current.Id,
			Operator:       operator,
			Action:         model.ServerAuditActionOrganizationDisable,
			ObjectId:       strconv.FormatUint(uint64(current.Id), 10),
			Result:         model.ServerAuditResultSuccess,
			Context:        ctx,
		}); err != nil {
			return err
		}
		return tx.First(&updated, current.Id).Error
	})
	if err != nil {
		return nil, 0, err
	}
	return &updated, revoked, nil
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

// legacyDefaultGroupID resolves the default group of the lowest-id (default)
// organization for legacy single-tenant registration paths. A missing legacy
// organization schema or default organization row yields 0; an existing
// organization with a missing default group fails rather than borrowing
// another organization's group or literal id 1.
func legacyDefaultGroupID(db *gorm.DB) (uint, error) {
	if db == nil {
		return 0, errors.New("default group lookup: database is nil")
	}
	if !db.Migrator().HasTable(&model.Organization{}) || !db.Migrator().HasTable(&model.Group{}) {
		return 0, nil
	}
	var org model.Organization
	err := db.Order("id asc").First(&org).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("load default organization: %w", err)
	}
	return DefaultGroupIdFor(db, org.Id)
}
