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

// orgDeviceAttributionExpr is the single v1 device-to-organization rule:
// a verified owner's organization wins, otherwise the device group's
// organization, otherwise 0. Unverified owners and global staff never grant
// an organization attribution.
const orgDeviceAttributionExpr = "CASE WHEN peers.user_id > 0 AND peers.assignment_state = ? AND owner.id IS NOT NULL THEN CASE WHEN owner.role NOT IN (?, ?, ?) THEN owner.organization_id ELSE 0 END ELSE COALESCE(dg.organization_id, 0) END"

func orgDeviceAttributionArgs(orgID uint) []any {
	return []any{
		model.PeerAssignmentStateVerified,
		model.RoleAdmin, model.RoleOperator, model.RoleAuditor,
		orgID,
	}
}

func orgAttributedPeerQuery(db *gorm.DB, orgID uint, catalogOnly bool) *gorm.DB {
	tx := db.Model(&model.Peer{}).
		Joins("LEFT JOIN users AS owner ON owner.id = peers.user_id").
		Joins("LEFT JOIN device_groups AS dg ON dg.id = peers.group_id").
		Where(orgDeviceAttributionExpr+" = ?", orgDeviceAttributionArgs(orgID)...)
	if catalogOnly {
		tx = tx.Scopes(model.PeerCatalogScope())
	} else {
		tx = tx.Where("peers.match_state <> ?", model.PeerMatchStateRegistrationGone)
	}
	return tx
}

func countOrgDevices(db *gorm.DB, orgID uint, catalogOnly bool) (int64, error) {
	var count int64
	err := orgAttributedPeerQuery(db, orgID, catalogOnly).Count(&count).Error
	return count, err
}

func countOrgAssignedDevices(db *gorm.DB, orgID uint) (int64, error) {
	var count int64
	sub := orgMemberQuery(db.Model(&model.User{}).Select("id"), orgID)
	err := db.Model(&model.Peer{}).
		Where("user_id IN (?) AND assignment_state = ? AND match_state <> ?",
			sub, model.PeerAssignmentStateVerified, model.PeerMatchStateRegistrationGone).
		Count(&count).Error
	return count, err
}

func countOrgAddressBookEntries(db *gorm.DB, orgID uint) (int64, error) {
	var count int64
	sub := orgMemberQuery(db.Model(&model.User{}).Select("id"), orgID)
	err := db.Model(&model.AddressBook{}).Where("user_id IN (?)", sub).Count(&count).Error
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

// OrgLicenseStatus is the organization-scoped license projection. It carries
// no artifact, hash, license id, scope, public key configuration or global
// usage: only the installation state, expiry, features relevant to an
// organization, quotas, the organization's own usage and seat counts.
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

// orgLicenseFeatureDecision is the complete show/hide whitelist for known
// license features in the org projection. Every known feature has an explicit
// decision; unknown ids are never shown.
func orgLicenseFeatureDecision(id string) (visible bool, known bool) {
	switch id {
	case model.LicenseFeatureMultiUser,
		model.LicenseFeatureAddressBook,
		model.LicenseFeatureDeviceGroups,
		model.LicenseFeatureAudit,
		model.LicenseFeatureConcurrentRelayLimit,
		model.LicenseFeatureRelayBandwidthLimit:
		return true, true
	case model.LicenseFeatureSSO,
		model.LicenseFeatureLDAP,
		model.LicenseFeatureWebClient,
		model.LicenseFeatureCustomClientBuilder,
		model.LicenseFeatureAPITokens:
		return false, true
	default:
		return false, false
	}
}

func orgVisibleLicenseFeatures(ids []string, visible bool) []string {
	filtered := make([]string, 0, len(ids))
	for _, id := range ids {
		show, known := orgLicenseFeatureDecision(id)
		if known && show == visible {
			filtered = append(filtered, id)
		}
	}
	return filtered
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
		Features:           orgVisibleLicenseFeatures(SortedLicenseFeatureIDs(ent.Features), true),
		DeniedFeatures:     orgVisibleLicenseFeatures(DeniedLicenseFeatureIDs(ent.Features), false),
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
	var seats int64
	if err := orgMemberQuery(db.Model(&model.User{}), scope.OrgId).
		Where("status = ?", model.COMMON_STATUS_ENABLE).Count(&seats).Error; err != nil {
		return nil, fmt.Errorf("count organization seats: %w", err)
	}
	status.SeatsUsed = uint64(seats)
	return status, nil
}
