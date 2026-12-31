package service

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

const orgMemberFilter = "organization_id = ? AND role NOT IN (?, ?, ?) AND org_role IN (?, ?)"

func orgMemberArgs(orgID uint) []any {
	return []any{
		orgID,
		model.RoleAdmin, model.RoleOperator, model.RoleAuditor,
		model.OrgRoleAdmin, model.OrgRoleMember,
	}
}

func orgMemberQuery(db *gorm.DB, orgID uint) *gorm.DB {
	return db.Where(orgMemberFilter, orgMemberArgs(orgID)...)
}

// countOrgDevices counts peers owned by orgID. Catalog counts use the same
// catalog scope as the global device directory; non-catalog counts use the
// global ManagedDeviceCount predicate: a stored owner or device group on a row
// that is not registration_gone.
func countOrgDevices(db *gorm.DB, orgID uint, catalogOnly bool) (int64, error) {
	tx := db.Model(&model.Peer{}).Where("organization_id = ?", orgID)
	if catalogOnly {
		tx = tx.Scopes(model.PeerCatalogScope())
	} else {
		tx = tx.Where("(user_id > 0 OR group_id > 0) AND match_state <> ?", model.PeerMatchStateRegistrationGone)
	}
	var count int64
	err := tx.Count(&count).Error
	return count, err
}

// countOrgAssignedDevices uses the same assignment predicate as the global
// AssignedDeviceCount: any stored owner on a non-gone row, restricted to peers
// owned by orgID.
func countOrgAssignedDevices(db *gorm.DB, orgID uint) (int64, error) {
	var count int64
	err := db.Model(&model.Peer{}).
		Where("organization_id = ? AND user_id > 0 AND match_state <> ?",
			orgID, model.PeerMatchStateRegistrationGone).
		Count(&count).Error
	return count, err
}

func countOrgAddressBookEntries(db *gorm.DB, orgID uint) (int64, error) {
	var count int64
	sub := orgMemberQuery(db.Model(&model.User{}).Select("id"), orgID)
	err := db.Model(&model.AddressBook{}).Where("user_id IN (?)", sub).Count(&count).Error
	return count, err
}

// orgSeatQuery selects the members that occupy an organization seat: enabled
// self-service accounts with a valid organization role. Disabled accounts and
// global staff never consume a seat.
func orgSeatQuery(db *gorm.DB, orgID uint) *gorm.DB {
	return db.Model(&model.User{}).Where(
		"organization_id = ? AND role = ? AND org_role IN (?, ?) AND status = ?",
		orgID, model.RoleSelfService, model.OrgRoleAdmin, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
}

func countOrgSeats(db *gorm.DB, orgID uint) (int64, error) {
	var count int64
	err := orgSeatQuery(db, orgID).Count(&count).Error
	return count, err
}

func orgQuotaUsage(db *gorm.DB, orgID uint, name string) (uint64, error) {
	if db == nil {
		return 0, nil
	}
	switch name {
	case model.LicenseQuotaUsers:
		var count int64
		err := orgMemberQuery(db.Model(&model.User{}), orgID).Count(&count).Error
		return uint64(count), err
	case model.LicenseQuotaManagedDevices:
		count, err := countOrgDevices(db, orgID, false)
		return uint64(count), err
	case model.LicenseQuotaAssignments:
		count, err := countOrgAssignedDevices(db, orgID)
		return uint64(count), err
	case model.LicenseQuotaAddressBookEntries:
		count, err := countOrgAddressBookEntries(db, orgID)
		return uint64(count), err
	case model.LicenseQuotaRelayChannels:
		return 0, nil
	default:
		return 0, nil
	}
}

// OrgDashboardStats contains only counts for one organization context.
type OrgDashboardStats struct {
	OrganizationId    uint  `json:"organization_id"`
	TotalUsers        int64 `json:"total_users"`
	EnabledUsers      int64 `json:"enabled_users"`
	DisabledUsers     int64 `json:"disabled_users"`
	TotalGroups       int64 `json:"total_groups"`
	TotalDeviceGroups int64 `json:"total_device_groups"`
	TotalDevices      int64 `json:"total_devices"`
}

// OrgDashboardForScope returns organization-only counters. The scope must be
// a concrete organization; foreign rows never enter any count.
func OrgDashboardForScope(db *gorm.DB, scope Scope) (*OrgDashboardStats, error) {
	if err := scope.RequireOrg(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("org dashboard: database is nil")
	}
	org, err := loadEnabledOrganization(db, scope.OrgId)
	if err != nil {
		return nil, err
	}
	stats := &OrgDashboardStats{OrganizationId: org.Id}
	users := orgMemberQuery(db.Model(&model.User{}), scope.OrgId)
	if err := users.Count(&stats.TotalUsers).Error; err != nil {
		return nil, err
	}
	if err := orgMemberQuery(db.Model(&model.User{}), scope.OrgId).
		Where("status = ?", model.COMMON_STATUS_ENABLE).Count(&stats.EnabledUsers).Error; err != nil {
		return nil, err
	}
	if err := orgMemberQuery(db.Model(&model.User{}), scope.OrgId).
		Where("status = ?", model.COMMON_STATUS_DISABLED).Count(&stats.DisabledUsers).Error; err != nil {
		return nil, err
	}
	if err := db.Model(&model.Group{}).Where("organization_id = ?", scope.OrgId).
		Count(&stats.TotalGroups).Error; err != nil {
		return nil, err
	}
	if err := db.Model(&model.DeviceGroup{}).Where("organization_id = ?", scope.OrgId).
		Count(&stats.TotalDeviceGroups).Error; err != nil {
		return nil, err
	}
	devices, err := countOrgDevices(db, scope.OrgId, true)
	if err != nil {
		return nil, err
	}
	stats.TotalDevices = devices
	return stats, nil
}

// ListOrgUsersChecked pages only the members of scope's organization. Global
// staff accounts are excluded even when their row carries an organization id.
func ListOrgUsersChecked(db *gorm.DB, scope Scope, page, pageSize uint, where func(*gorm.DB)) (*model.UserList, error) {
	if err := scope.RequireOrg(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("org user list: database is nil")
	}
	if _, err := loadEnabledOrganization(db, scope.OrgId); err != nil {
		return nil, err
	}
	res := &model.UserList{Users: []*model.User{}}
	res.SetRequest(page, pageSize)
	tx, err := ScopeQuery(db.Model(&model.User{}), scope)
	if err != nil {
		return nil, err
	}
	tx = tx.Where("role NOT IN (?, ?, ?) AND org_role IN (?, ?)",
		model.RoleAdmin, model.RoleOperator, model.RoleAuditor,
		model.OrgRoleAdmin, model.OrgRoleMember)
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return nil, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.Users).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// OrgUserByIdInScope loads one organization member inside scope. The scope
// must be a concrete enabled organization; global staff accounts, organization
// 0 accounts and foreign-organization accounts are indistinguishable from a
// missing row.
func OrgUserByIdInScope(db *gorm.DB, scope Scope, id uint) (*model.User, error) {
	if err := scope.RequireOrg(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("org user detail: database is nil")
	}
	if _, err := loadEnabledOrganization(db, scope.OrgId); err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var user model.User
	if err := orgMemberQuery(db.Model(&model.User{}), scope.OrgId).
		Where("id = ?", id).First(&user).Error; err != nil {
		return nil, err
	}
	return &user, nil
}

// OrgLicenseStatus is the organization-scoped license projection. It carries
// no artifact, hash, license id, scope, public key configuration or global
// usage: only the installation state, expiry, complete known granted and
// denied feature sets, quotas, the organization's own usage and seat counts.
type OrgLicenseStatus struct {
	Profile            string            `json:"profile"`
	Enforced           bool              `json:"enforced"`
	State              string            `json:"state"`
	StateReason        string            `json:"state_reason"`
	Pro                bool              `json:"pro"`
	Features           []string          `json:"features"`
	DeniedFeatures     []string          `json:"denied_features"`
	Quotas             map[string]uint64 `json:"quotas"`
	Usage              map[string]uint64 `json:"usage"`
	OverQuota          []string          `json:"over_quota"`
	ExpiresAt          int64             `json:"expires_at"`
	GraceUntil         int64             `json:"grace_until"`
	Warnings           []LicenseWarning  `json:"warnings"`
	GracePeriodSeconds int64             `json:"grace_period_seconds"`
	Now                int64             `json:"now"`
	SeatLimit          int               `json:"seat_limit"`
	SeatsUsed          uint64            `json:"seats_used"`
}

// OrgLicenseStatusForScope builds the read-only license projection for one
// organization. Usage is counted only for members/devices attributed to that
// organization.
func OrgLicenseStatusForScope(db *gorm.DB, scope Scope) (*OrgLicenseStatus, error) {
	if err := scope.RequireOrg(); err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("org license: database is nil")
	}
	org, err := loadEnabledOrganization(db, scope.OrgId)
	if err != nil {
		return nil, err
	}
	var ent Entitlements
	nowUnix := time.Now().UTC().Unix()
	if svc := license(); svc != nil {
		ent = svc.Entitlements()
		nowUnix = svc.now().Unix()
	} else {
		ent = evaluateLicenseEntitlements(
			&licenseSnapshot{profile: model.LicenseProfileOff},
			time.Now().UTC(),
			config.DefaultLicenseClockSkew,
		)
	}
	status := &OrgLicenseStatus{
		Profile:            ent.Profile,
		Enforced:           ent.Enforced,
		State:              ent.State,
		StateReason:        ent.StateReason,
		Pro:                ent.Pro,
		Features:           SortedLicenseFeatureIDs(ent.Features),
		DeniedFeatures:     DeniedLicenseFeatureIDs(ent.Features),
		Quotas:             map[string]uint64{},
		Usage:              map[string]uint64{},
		OverQuota:          []string{},
		ExpiresAt:          ent.ExpiresAt,
		GraceUntil:         ent.GraceUntil,
		Warnings:           ent.Warnings,
		GracePeriodSeconds: LicenseGracePeriodSeconds,
		Now:                nowUnix,
		SeatLimit:          org.SeatLimit,
	}
	if status.Warnings == nil {
		status.Warnings = []LicenseWarning{}
	}
	for name, value := range ent.Quotas {
		if model.IsKnownLicenseQuota(name) {
			status.Quotas[name] = value
		}
	}
	for _, name := range model.LicenseQuotaNames() {
		if name == model.LicenseQuotaRelayChannels {
			continue
		}
		used, err := orgQuotaUsage(db, scope.OrgId, name)
		if err != nil {
			if Logger != nil {
				Logger.Warn("organization license quota usage unavailable", "quota", name, "error", err)
			}
			continue
		}
		status.Usage[name] = used
		if limit, ok := ent.Quota(name); ok && used > limit {
			status.OverQuota = append(status.OverQuota, name)
		}
	}
	seats, err := countOrgSeats(db, scope.OrgId)
	if err != nil {
		return nil, fmt.Errorf("count organization seats: %w", err)
	}
	status.SeatsUsed = uint64(seats)
	return status, nil
}
