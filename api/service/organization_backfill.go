package service

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

var (
	// ErrOrganizationStartupGuardMissing reports that the mutation_guards
	// table or its global row is absent; startup fails closed.
	ErrOrganizationStartupGuardMissing = errors.New("organization startup: mutation guard row is missing")
	// ErrOrganizationStartupUnresolvedSelfService reports self-service accounts
	// still at organization_id = 0 after startup attribution.
	ErrOrganizationStartupUnresolvedSelfService = errors.New("organization startup: self-service accounts remain without an organization")
	// ErrOrganizationStartupMissingUsernameKey reports non-empty usernames that
	// have no canonical username_key after key repair (for example a canonical
	// username collision).
	ErrOrganizationStartupMissingUsernameKey = errors.New("organization startup: accounts with a username lack a canonical username key")
)

// OrganizationStartupReport contains only counts from the idempotent
// organization attribution performed before flag-on serving.
type OrganizationStartupReport struct {
	AttributedGroups             int64
	AttributedDeviceGroups       int64
	AttributedUsers              int64
	AttributedDeviceTokens       int64
	AttributedDeviceDeployments  int64
	ConflictingDeviceDeployments int64
	NormalizedGlobalStaffUsers   int64
}

func organizationColumnReady(db *gorm.DB, value any, column string) bool {
	return db.Migrator().HasTable(value) && db.Migrator().HasColumn(value, column)
}

func ensureDefaultOrganizationForBackfill(db *gorm.DB) (uint, error) {
	return EnsureDefaultOrganization(db)
}

func ensureDefaultGroupForBackfill(db *gorm.DB, defaultOrgID uint) (uint, error) {
	if !organizationColumnReady(db, &model.Group{}, "organization_id") {
		return 0, nil
	}
	if err := EnsureOrganizationGroups(db, defaultOrgID); err != nil {
		return 0, err
	}
	return DefaultGroupIdFor(db, defaultOrgID)
}

func attributeOrganizationZeroGroups(db *gorm.DB, defaultOrgID uint) (int64, int64, error) {
	var groups, deviceGroups int64
	if organizationColumnReady(db, &model.Group{}, "organization_id") {
		res := db.Model(&model.Group{}).Where("organization_id = 0").
			UpdateColumn("organization_id", defaultOrgID)
		if res.Error != nil {
			return 0, 0, fmt.Errorf("backfill groups organization: %w", res.Error)
		}
		groups = res.RowsAffected
	}
	if organizationColumnReady(db, &model.DeviceGroup{}, "organization_id") {
		res := db.Model(&model.DeviceGroup{}).Where("organization_id = 0").
			UpdateColumn("organization_id", defaultOrgID)
		if res.Error != nil {
			return 0, 0, fmt.Errorf("backfill device_groups organization: %w", res.Error)
		}
		deviceGroups = res.RowsAffected
	}
	return groups, deviceGroups, nil
}

func attributeOrganizationZeroSelfServiceUsers(db *gorm.DB, defaultOrgID, defaultGroupID uint) (int64, error) {
	if !organizationColumnReady(db, &model.User{}, "organization_id") ||
		!organizationColumnReady(db, &model.User{}, "org_role") {
		return 0, nil
	}
	var candidates []model.User
	if err := db.Select("id", "group_id", "org_role").
		Where("organization_id = 0 AND role = ?", model.RoleSelfService).
		Order("id asc").Find(&candidates).Error; err != nil {
		return 0, fmt.Errorf("load legacy self-service users: %w", err)
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	groupsHaveOrg := organizationColumnReady(db, &model.Group{}, "organization_id")
	groupOrgs := make(map[uint]uint)
	if groupsHaveOrg {
		groupIDs := make([]uint, 0)
		seen := make(map[uint]struct{})
		for _, user := range candidates {
			if user.GroupId == 0 {
				continue
			}
			if _, ok := seen[user.GroupId]; ok {
				continue
			}
			seen[user.GroupId] = struct{}{}
			groupIDs = append(groupIDs, user.GroupId)
		}
		const batchSize = 500
		for start := 0; start < len(groupIDs); start += batchSize {
			batch := groupIDs[start:min(start+batchSize, len(groupIDs))]
			var groups []model.Group
			if err := db.Select("id", "organization_id").Where("id IN ?", batch).Find(&groups).Error; err != nil {
				return 0, fmt.Errorf("load legacy user groups: %w", err)
			}
			for _, group := range groups {
				groupOrgs[group.Id] = group.OrganizationId
			}
		}
	}
	var attributed int64
	for _, user := range candidates {
		updates := map[string]any{}
		switch {
		case user.GroupId == 0:
			updates["organization_id"] = defaultOrgID
			if !validOrganizationRole(user.OrgRole) {
				updates["org_role"] = model.OrgRoleMember
			}
			if defaultGroupID > 0 {
				updates["group_id"] = defaultGroupID
			}
		default:
			groupOrg, ok := groupOrgs[user.GroupId]
			if !ok || !groupsHaveOrg || groupOrg != defaultOrgID {
				continue
			}
			updates["organization_id"] = defaultOrgID
			if !validOrganizationRole(user.OrgRole) {
				updates["org_role"] = model.OrgRoleMember
			}
		}
		res := db.Model(&model.User{}).
			Where("id = ? AND organization_id = 0", user.Id).
			UpdateColumns(updates)
		if res.Error != nil {
			return 0, fmt.Errorf("backfill user organization: %w", res.Error)
		}
		attributed += res.RowsAffected
	}
	return attributed, nil
}

// normalizeGlobalStaffMembershipForStartup clears non-canonical organization
// membership from global-staff rows while organizations are enabled, preserving
// group_id and leaving non-global rows untouched.
func normalizeGlobalStaffMembershipForStartup(db *gorm.DB) (int64, error) {
	if !organizationsFeatureEnabled() {
		return 0, nil
	}
	if !organizationColumnReady(db, &model.User{}, "organization_id") ||
		!organizationColumnReady(db, &model.User{}, "org_role") {
		return 0, nil
	}
	res := db.Model(&model.User{}).
		Where("role IN ? AND (organization_id <> 0 OR org_role <> '')",
			[]model.Role{model.RoleAdmin, model.RoleOperator, model.RoleAuditor}).
		UpdateColumns(map[string]any{"organization_id": 0, "org_role": ""})
	if res.Error != nil {
		return 0, fmt.Errorf("normalize global staff organization membership: %w", res.Error)
	}
	return res.RowsAffected, nil
}

type peerOrganizationRow struct {
	RowId           uint    `gorm:"column:row_id"`
	UserId          uint    `gorm:"column:user_id"`
	GroupId         uint    `gorm:"column:group_id"`
	AssignmentState int     `gorm:"column:assignment_state"`
	OwnerId         *uint   `gorm:"column:owner_id"`
	OwnerRole       *string `gorm:"column:owner_role"`
	OwnerOrg        *uint   `gorm:"column:owner_organization_id"`
	GroupOrg        *uint   `gorm:"column:group_organization_id"`
}

// peerOrganizationForBackfill applies the v1 attribution rules strictly in
// order: verified global-staff owner -> 0; verified non-global owner whose
// group belongs to another organization -> 0; verified non-global owner with
// organization > 0 and either no group or a group in the same organization ->
// owner organization; otherwise group organization when > 0; otherwise 0.
// Rule 1 wins over the group fallback.
func peerOrganizationForBackfill(row peerOrganizationRow) uint {
	verifiedOwner := row.AssignmentState == model.PeerAssignmentStateVerified &&
		row.UserId > 0 && row.OwnerId != nil
	if verifiedOwner {
		role := model.RoleSelfService
		if row.OwnerRole != nil && *row.OwnerRole != "" {
			role = model.Role(*row.OwnerRole)
		}
		if isGlobalStaffRole(role) {
			return 0
		}
		ownerOrg := uint(0)
		if row.OwnerOrg != nil {
			ownerOrg = *row.OwnerOrg
		}
		groupOrg := uint(0)
		hasGroup := row.GroupId > 0 && row.GroupOrg != nil
		if hasGroup {
			groupOrg = *row.GroupOrg
		}
		if hasGroup && groupOrg > 0 && groupOrg != ownerOrg {
			return 0
		}
		if ownerOrg > 0 {
			if row.GroupId == 0 || (hasGroup && groupOrg == ownerOrg) {
				return ownerOrg
			}
			return 0
		}
		return 0
	}
	if row.GroupId > 0 && row.GroupOrg != nil && *row.GroupOrg > 0 {
		return *row.GroupOrg
	}
	return 0
}

func backfillPeerOrganizations(db *gorm.DB) (int64, error) {
	if !organizationColumnReady(db, &model.Peer{}, "organization_id") {
		return 0, nil
	}
	if !db.Migrator().HasTable(&model.User{}) || !db.Migrator().HasTable(&model.DeviceGroup{}) {
		return 0, nil
	}
	var rows []peerOrganizationRow
	query := db.Table("peers AS p").
		Select(`p.row_id, p.user_id, p.group_id, p.assignment_state,
			u.id AS owner_id, u.role AS owner_role, u.organization_id AS owner_organization_id,
			dg.organization_id AS group_organization_id`).
		Joins("LEFT JOIN users AS u ON u.id = p.user_id").
		Joins("LEFT JOIN device_groups AS dg ON dg.id = p.group_id").
		Where("p.organization_id = 0")
	if err := query.Scan(&rows).Error; err != nil {
		return 0, fmt.Errorf("load unassigned peers: %w", err)
	}
	byOrg := make(map[uint][]uint)
	for _, row := range rows {
		if orgID := peerOrganizationForBackfill(row); orgID > 0 {
			byOrg[orgID] = append(byOrg[orgID], row.RowId)
		}
	}
	orgIDs := make([]uint, 0, len(byOrg))
	for orgID := range byOrg {
		orgIDs = append(orgIDs, orgID)
	}
	sort.Slice(orgIDs, func(i, j int) bool { return orgIDs[i] < orgIDs[j] })
	var attributed int64
	const batchSize = 500
	for _, orgID := range orgIDs {
		rowIDs := byOrg[orgID]
		for start := 0; start < len(rowIDs); start += batchSize {
			batch := rowIDs[start:min(start+batchSize, len(rowIDs))]
			res := db.Model(&model.Peer{}).
				Where("row_id IN ? AND organization_id = 0", batch).
				UpdateColumn("organization_id", orgID)
			if res.Error != nil {
				return 0, fmt.Errorf("backfill peer organization: %w", res.Error)
			}
			attributed += res.RowsAffected
		}
	}
	return attributed, nil
}

func backfillLoginLogOrganizations(db *gorm.DB) (int64, error) {
	if !organizationColumnReady(db, &model.LoginLog{}, "organization_id") ||
		!organizationColumnReady(db, &model.User{}, "organization_id") {
		return 0, nil
	}
	sub := db.Model(&model.User{}).Select("id").Where("organization_id > 0")
	res := db.Model(&model.LoginLog{}).
		Where("organization_id = 0 AND user_id IN (?)", sub).
		UpdateColumn("organization_id", gorm.Expr("(SELECT u.organization_id FROM users u WHERE u.id = login_logs.user_id)"))
	if res.Error != nil {
		return 0, fmt.Errorf("backfill login_logs organization: %w", res.Error)
	}
	return res.RowsAffected, nil
}

func backfillAuditOrganizations(db *gorm.DB, value any, table string) (int64, error) {
	if !organizationColumnReady(db, value, "organization_id") ||
		!organizationColumnReady(db, value, "registration_guid") ||
		!organizationColumnReady(db, &model.Peer{}, "organization_id") {
		return 0, nil
	}
	sub := db.Model(&model.Peer{}).Select("guid").
		Where("guid IS NOT NULL AND organization_id > 0")
	res := db.Model(value).
		Where("organization_id = 0 AND registration_guid IN (?)", sub).
		UpdateColumn("organization_id",
			gorm.Expr("(SELECT p.organization_id FROM peers p WHERE p.guid = "+table+".registration_guid)"))
	if res.Error != nil {
		return 0, fmt.Errorf("backfill %s organization: %w", table, res.Error)
	}
	return res.RowsAffected, nil
}

func backfillDeviceTokenAndDeploymentOrganizations(db *gorm.DB, defaultOrgID uint) (int64, int64, int64, error) {
	var tokens, deployments, conflicts int64
	if organizationColumnReady(db, &model.DeviceApiToken{}, "organization_id") {
		res := db.Model(&model.DeviceApiToken{}).Where("organization_id = 0").
			UpdateColumn("organization_id", defaultOrgID)
		if res.Error != nil {
			return 0, 0, 0, fmt.Errorf("backfill device_api_tokens organization: %w", res.Error)
		}
		tokens = res.RowsAffected
	}
	if !organizationColumnReady(db, &model.DeviceDeployment{}, "organization_id") {
		return tokens, 0, 0, nil
	}
	if organizationColumnReady(db, &model.Peer{}, "organization_id") {
		conflictSub := db.Model(&model.Peer{}).Select("id").
			Where("organization_id > 0 AND organization_id <> ?", defaultOrgID)
		if err := db.Model(&model.DeviceDeployment{}).
			Where("organization_id = 0 AND id IN (?)", conflictSub).
			Count(&conflicts).Error; err != nil {
			return 0, 0, 0, fmt.Errorf("count conflicting device deployments: %w", err)
		}
		res := db.Model(&model.DeviceDeployment{}).
			Where("organization_id = 0 AND id NOT IN (?)", conflictSub).
			UpdateColumn("organization_id", defaultOrgID)
		if res.Error != nil {
			return 0, 0, 0, fmt.Errorf("backfill device_deployments organization: %w", res.Error)
		}
		deployments = res.RowsAffected
		return tokens, deployments, conflicts, nil
	}
	res := db.Model(&model.DeviceDeployment{}).Where("organization_id = 0").
		UpdateColumn("organization_id", defaultOrgID)
	if res.Error != nil {
		return 0, 0, 0, fmt.Errorf("backfill device_deployments organization: %w", res.Error)
	}
	return tokens, res.RowsAffected, 0, nil
}

const historicalEmailPageSize = 500

func backfillHistoricalEmailLinkEligible(db *gorm.DB) error {
	return backfillHistoricalEmailLinkEligibleWithPageSize(db, historicalEmailPageSize)
}

// backfillHistoricalEmailLinkEligibleWithPageSize runs inside the caller's
// marker-gated migration transaction without opening or committing its own. It
// streams users by keyset pages so memory stays bounded by the page size.
func backfillHistoricalEmailLinkEligibleWithPageSize(db *gorm.DB, pageSize int) error {
	if !organizationColumnReady(db, &model.User{}, "email_link_eligible") ||
		!organizationColumnReady(db, &model.User{}, "email_key") {
		return nil
	}
	if pageSize <= 0 {
		pageSize = historicalEmailPageSize
	}
	var lastID uint
	for {
		var page []model.User
		if err := db.Model(&model.User{}).
			Select("id", "email", "email_link_eligible", "email_key").
			Where("id > ?", lastID).
			Order("id asc").
			Limit(pageSize).
			Find(&page).Error; err != nil {
			return fmt.Errorf("load historical emails: %w", err)
		}
		if len(page) == 0 {
			return nil
		}
		eligibleIDs := make([]uint, 0, len(page))
		clearIDs := make([]uint, 0, len(page))
		for i := range page {
			user := &page[i]
			if strings.TrimSpace(user.Email) != "" {
				if !user.EmailLinkEligible {
					eligibleIDs = append(eligibleIDs, user.Id)
				}
				continue
			}
			if user.EmailLinkEligible || user.EmailKey != nil {
				clearIDs = append(clearIDs, user.Id)
			}
		}
		if err := updateHistoricalEmailEligibility(db, eligibleIDs, clearIDs); err != nil {
			return err
		}
		if len(page) < pageSize {
			return nil
		}
		lastID = page[len(page)-1].Id
	}
}

func updateHistoricalEmailEligibility(db *gorm.DB, eligibleIDs, clearIDs []uint) error {
	const batchSize = 500
	for start := 0; start < len(eligibleIDs); start += batchSize {
		end := min(start+batchSize, len(eligibleIDs))
		if err := db.Model(&model.User{}).Where("id IN ?", eligibleIDs[start:end]).
			UpdateColumn("email_link_eligible", true).Error; err != nil {
			return fmt.Errorf("mark historical email eligible: %w", err)
		}
	}
	for start := 0; start < len(clearIDs); start += batchSize {
		end := min(start+batchSize, len(clearIDs))
		if err := db.Model(&model.User{}).Where("id IN ?", clearIDs[start:end]).
			UpdateColumns(map[string]any{"email_link_eligible": false, "email_key": nil}).Error; err != nil {
			return fmt.Errorf("clear non-eligible historical email: %w", err)
		}
	}
	return nil
}

// BackfillOrganizationDataV314 applies the one-time schema-314 organization
// data attribution inside the caller's marker-gated transaction. It touches
// only rows whose organization_id is 0, never changes already-attributed rows,
// leaves personal tables untouched and keeps historical server_audits at 0.
func BackfillOrganizationDataV314(db *gorm.DB) error {
	if db == nil {
		return errors.New("backfill organization data v314: database is nil")
	}
	if !db.Migrator().HasTable(&model.Organization{}) {
		return nil
	}
	defaultOrgID, err := ensureDefaultOrganizationForBackfill(db)
	if err != nil {
		return err
	}
	if _, _, err := attributeOrganizationZeroGroups(db, defaultOrgID); err != nil {
		return err
	}
	defaultGroupID, err := ensureDefaultGroupForBackfill(db, defaultOrgID)
	if err != nil {
		return err
	}
	if _, err := attributeOrganizationZeroSelfServiceUsers(db, defaultOrgID, defaultGroupID); err != nil {
		return err
	}
	if _, err := backfillPeerOrganizations(db); err != nil {
		return err
	}
	if _, err := backfillLoginLogOrganizations(db); err != nil {
		return err
	}
	if _, err := backfillAuditOrganizations(db, &model.AuditConn{}, "audit_conns"); err != nil {
		return err
	}
	if _, err := backfillAuditOrganizations(db, &model.AuditFile{}, "audit_files"); err != nil {
		return err
	}
	if _, _, _, err := backfillDeviceTokenAndDeploymentOrganizations(db, defaultOrgID); err != nil {
		return err
	}
	if err := backfillHistoricalEmailLinkEligible(db); err != nil {
		return err
	}
	return nil
}

func attributeOrganizationZeroRowsForStartup(tx *gorm.DB, report *OrganizationStartupReport) error {
	if !tx.Migrator().HasTable(&model.Organization{}) {
		return errors.New("organization startup: organizations table is missing")
	}
	defaultOrgID, err := ensureDefaultOrganizationForBackfill(tx)
	if err != nil {
		return err
	}
	groups, deviceGroups, err := attributeOrganizationZeroGroups(tx, defaultOrgID)
	if err != nil {
		return err
	}
	report.AttributedGroups += groups
	report.AttributedDeviceGroups += deviceGroups
	defaultGroupID, err := ensureDefaultGroupForBackfill(tx, defaultOrgID)
	if err != nil {
		return err
	}
	users, err := attributeOrganizationZeroSelfServiceUsers(tx, defaultOrgID, defaultGroupID)
	if err != nil {
		return err
	}
	report.AttributedUsers += users
	normalized, err := normalizeGlobalStaffMembershipForStartup(tx)
	if err != nil {
		return err
	}
	report.NormalizedGlobalStaffUsers += normalized
	tokens, deployments, conflicts, err := backfillDeviceTokenAndDeploymentOrganizations(tx, defaultOrgID)
	if err != nil {
		return err
	}
	report.AttributedDeviceTokens += tokens
	report.AttributedDeviceDeployments += deployments
	report.ConflictingDeviceDeployments += conflicts
	return nil
}

// ValidateOrganizationStartup performs the flag-on fail-closed startup checks:
// the mutation_guards global row exists, no self-service account remains at
// organization_id = 0, and every non-empty username has a canonical
// username_key. Email duplicates are intentionally accepted. Error messages
// carry only counts and never expose account names, emails or organization
// names.
func ValidateOrganizationStartup(db *gorm.DB) error {
	if db == nil {
		return errors.New("organization startup validation: database is nil")
	}
	if !db.Migrator().HasTable(&model.MutationGuard{}) ||
		!organizationColumnReady(db, &model.User{}, "username_key") ||
		!organizationColumnReady(db, &model.User{}, "organization_id") {
		if !db.Migrator().HasTable(&model.User{}) {
			return errors.New("organization startup: users table is missing")
		}
		if !db.Migrator().HasTable(&model.MutationGuard{}) {
			return ErrOrganizationStartupGuardMissing
		}
		if !organizationColumnReady(db, &model.User{}, "username_key") {
			return ErrOrganizationStartupMissingUsernameKey
		}
		return errors.New("organization startup: users organization column is missing")
	}
	var guardCount int64
	if err := db.Model(&model.MutationGuard{}).
		Where("name = ?", model.MutationGuardGlobal).Count(&guardCount).Error; err != nil {
		return fmt.Errorf("organization startup: check mutation guard: %w", err)
	}
	if guardCount == 0 {
		return ErrOrganizationStartupGuardMissing
	}
	var unresolved int64
	if err := db.Model(&model.User{}).
		Where("organization_id = 0 AND role = ?", model.RoleSelfService).
		Count(&unresolved).Error; err != nil {
		return fmt.Errorf("organization startup: count unresolved self-service accounts: %w", err)
	}
	if unresolved > 0 {
		return fmt.Errorf("%w: %d account(s)", ErrOrganizationStartupUnresolvedSelfService, unresolved)
	}
	var missingKeys int64
	if err := db.Model(&model.User{}).
		Where("username <> '' AND username_key IS NULL").
		Count(&missingKeys).Error; err != nil {
		return fmt.Errorf("organization startup: count missing username keys: %w", err)
	}
	if missingKeys > 0 {
		return fmt.Errorf("%w: %d account(s)", ErrOrganizationStartupMissingUsernameKey, missingKeys)
	}
	return nil
}

// PrepareOrganizationStartup runs the idempotent flag-on startup attribution
// for legacy organization_id = 0 groups, device groups, self-service users,
// device tokens and device deployments (peer rows are deliberately not
// attributed at startup), clears non-canonical organization membership from
// global-staff rows while preserving group_id, then applies
// ValidateOrganizationStartup in the same transaction. Conflicting deployments
// stay at 0 and are counted in the report. The caller has already run
// EnsureIdentityKeys.
func PrepareOrganizationStartup(db *gorm.DB) (*OrganizationStartupReport, error) {
	if db == nil {
		return nil, errors.New("organization startup: database is nil")
	}
	report := &OrganizationStartupReport{}
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := attributeOrganizationZeroRowsForStartup(tx, report); err != nil {
			return err
		}
		return ValidateOrganizationStartup(tx)
	})
	return report, err
}
