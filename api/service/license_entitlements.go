package service

import (
	"errors"
	"fmt"
	"sync"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// Entitlement rejection codes. They are stable machine-readable reasons,
// distinct from authentication failures and ACL denials: a caller can tell
// "your license does not include this" from "you are not allowed to do this".
const (
	// EntitlementCodeFeature rejects a route or method of a commercial
	// feature that the effective entitlements do not include.
	EntitlementCodeFeature = "feature_not_included"
	// EntitlementCodeQuota rejects a new operation that would exceed an
	// effective quota. Existing rows are never affected.
	EntitlementCodeQuota = "quota_exceeded"
)

// EntitlementError is the bounded rejection of a commercial operation. It
// never carries license content, artifact bytes or key material.
type EntitlementError struct {
	Code    string
	Feature string
	Quota   string
	Limit   uint64
	Used    uint64
}

func (e *EntitlementError) Error() string {
	switch e.Code {
	case EntitlementCodeFeature:
		return "feature not included in the current license"
	case EntitlementCodeQuota:
		return fmt.Sprintf("quota exceeded: %s (%d/%d)", e.Quota, e.Used, e.Limit)
	default:
		return "operation is not allowed by the current license"
	}
}

// EntitlementCode returns the stable rejection code (see EntitlementCode*).
func (e *EntitlementError) EntitlementCode() string { return e.Code }

// EntitlementMessage returns the safe user-facing message. It is the same text
// as Error() so a controller can forward it without inspecting the error.
func (e *EntitlementError) EntitlementMessage() string { return e.Error() }

func newFeatureEntitlementError(feature string) *EntitlementError {
	return &EntitlementError{Code: EntitlementCodeFeature, Feature: feature}
}

func newQuotaEntitlementError(quota string, used, limit uint64) *EntitlementError {
	return &EntitlementError{Code: EntitlementCodeQuota, Quota: quota, Limit: limit, Used: used}
}

// license returns the process license service, or nil in a test/synthetic
// wiring that never initialized one. Production always initializes it in
// service.New; nil is treated as the unrestricted "off" profile by the
// internal helpers below.
func license() *LicenseService {
	if AllService == nil {
		return nil
	}
	return AllService.LicenseService
}

// FeatureEnabled reports whether a bounded feature id is available under the
// current entitlements. Unknown ids are never granted; a nil service (tests
// only) preserves the unrestricted default.
func (s *LicenseService) FeatureEnabled(id string) bool {
	if s == nil {
		return true
	}
	return s.Entitlements().FeatureEnabled(id)
}

// CheckFeature returns an EntitlementError when the feature is not included in
// the effective entitlements. With the activation profile off it always
// succeeds, preserving an existing installation.
func (s *LicenseService) CheckFeature(id string) error {
	if s == nil || s.FeatureEnabled(id) {
		return nil
	}
	return newFeatureEntitlementError(id)
}

// CheckQuota verifies that one more unit of a quota fits. An unset or zero
// quota means "no limit" and logs a warning instead of blocking. It never runs
// for deletes or updates of existing rows: callers apply it only before a new
// create/assign operation.
func (s *LicenseService) CheckQuota(name string) error {
	return s.CheckQuotaAdditional(name, 1)
}

// CheckQuotaAdditional verifies that additional more units of a quota fit.
// It is used by batch creates to reject the whole batch instead of silently
// truncating it.
func (s *LicenseService) CheckQuotaAdditional(name string, additional uint64) error {
	if s == nil {
		return nil
	}
	if additional == 0 {
		return nil
	}
	if name == model.LicenseQuotaRelayChannels {
		// Relay channel and bandwidth limits belong to relay fair share (L3);
		// this package must not pretend to enforce them with a zero usage.
		return nil
	}
	ent := s.Entitlements()
	if !ent.Enforced {
		return nil
	}
	limit, ok := ent.Quota(name)
	if !ok {
		warnLicenseQuotaUnset(name)
		return nil
	}
	used, err := s.QuotaUsage(name)
	if err != nil {
		return err
	}
	if used+additional > limit {
		return newQuotaEntitlementError(name, used, limit)
	}
	return nil
}

// quotaMu serializes count-check-create so two concurrent creates cannot both
// pass a check that only one of them fits. It is process-local: a deployment
// with several API processes relies on the database itself for the final
// state, so the race can only overshoot by one operation per process.
var quotaMu sync.Mutex

// WithQuotas runs create while holding the quota lock after verifying every
// named quota has room for one more unit. A nil service runs create directly.
func (s *LicenseService) WithQuotas(names []string, create func() error) error {
	units := make(map[string]uint64, len(names))
	for _, name := range names {
		units[name] = 1
	}
	return s.WithQuotasAdditional(units, create)
}

// WithQuotasAdditional is the batch form of WithQuotas: it verifies that every
// named quota has room for the given additional units before running create,
// all under the same quota lock. The whole batch is checked before anything is
// written, so an over-quota batch is rejected instead of truncated. A nil
// service runs create directly.
func (s *LicenseService) WithQuotasAdditional(units map[string]uint64, create func() error) error {
	if len(units) == 0 {
		return create()
	}
	return s.WithQuotaLock(func(check func(name string, additional uint64) error) error {
		for name, additional := range units {
			if err := check(name, additional); err != nil {
				return err
			}
		}
		return create()
	})
}

// WithQuotaLock runs section while holding the quota lock. check verifies that
// additional units of a quota fit without re-acquiring the lock; section must do
// its counting and its write through check and one transaction, so no other
// create can interleave between them. Use it when the units are known only after
// a read that must itself be part of the serialized section. A nil service runs
// section with a check that always passes.
func (s *LicenseService) WithQuotaLock(section func(check func(name string, additional uint64) error) error) error {
	if s == nil {
		return section(func(string, uint64) error { return nil })
	}
	quotaMu.Lock()
	defer quotaMu.Unlock()
	return section(func(name string, additional uint64) error {
		return s.CheckQuotaAdditional(name, additional)
	})
}

// PeerQuotaNames maps a new peer row to the quotas it consumes under the
// current model: a centrally managed device (assigned to an account or to a
// device group) counts against managed_devices, and a device assigned to an
// account also counts against assignments.
func PeerQuotaNames(userID, groupID uint) []string {
	if userID == 0 && groupID == 0 {
		return nil
	}
	names := []string{model.LicenseQuotaManagedDevices}
	if userID > 0 {
		names = append(names, model.LicenseQuotaAssignments)
	}
	return names
}

// PeerQuotaDeltaNames is PeerQuotaNames for an existing row: it returns only
// the quotas that changing its ownership to (userID, groupID) would newly
// consume. A peer already counted as managed through its device group does not
// consume a second managed_devices slot when it is also bound to its account;
// assignments are charged only when the row gains an account owner.
func PeerQuotaDeltaNames(current *model.Peer, userID, groupID uint) []string {
	if current == nil {
		return PeerQuotaNames(userID, groupID)
	}
	var names []string
	if current.UserId == 0 && current.GroupId == 0 && (userID > 0 || groupID > 0) {
		names = append(names, model.LicenseQuotaManagedDevices)
	}
	if current.UserId == 0 && userID > 0 {
		names = append(names, model.LicenseQuotaAssignments)
	}
	return names
}

// IsEntitlementError reports whether err is a commercial entitlement
// rejection (feature not included or quota exceeded).
func IsEntitlementError(err error) bool {
	var rejection *EntitlementError
	return errors.As(err, &rejection)
}

// ManagedDeviceCount counts centrally managed devices under the current peer
// model: a peer row assigned to an account or to a device group. It is the
// single counting seam for the managed_devices quota.
//
// The parallel Device Management v1.4 refactor replaces this body with its
// match_state/assignment_state policy; callers and the quota name stay
// unchanged. Anonymous HBBS registrations are never rows of this table (they
// are pure HBBS registrations), so they never count as managed licensed
// devices.
func ManagedDeviceCount(db *gorm.DB) (int64, error) {
	if db == nil {
		return 0, nil
	}
	var count int64
	err := db.Model(&model.Peer{}).
		Where("user_id > 0 OR group_id > 0").
		Count(&count).Error
	return count, err
}

// AssignedDeviceCount counts devices assigned to an account. It is the
// conservative meaning of the assignments quota: any stored owner counts,
// while the Device Management assignment_state remains the permission model
// (an unverified legacy owner is not a permission but still occupies a slot).
func AssignedDeviceCount(db *gorm.DB) (int64, error) {
	if db == nil {
		return 0, nil
	}
	var count int64
	err := db.Model(&model.Peer{}).Where("user_id > 0").Count(&count).Error
	return count, err
}

// QuotaUsage returns the current usage of one quota. An unknown quota or a
// quota owned by a later package (relay_channels, enforced by relay fair
// share in L3) reports zero.
func (s *LicenseService) QuotaUsage(name string) (uint64, error) {
	switch name {
	case model.LicenseQuotaUsers:
		return countLicenseQuotaRows(&model.User{})
	case model.LicenseQuotaManagedDevices:
		count, err := ManagedDeviceCount(DB)
		return uint64(count), err
	case model.LicenseQuotaAddressBookEntries:
		return countLicenseQuotaRows(&model.AddressBook{})
	case model.LicenseQuotaAssignments:
		count, err := AssignedDeviceCount(DB)
		return uint64(count), err
	case model.LicenseQuotaRelayChannels:
		// Relay channel and bandwidth limits belong to relay fair share (L3).
		return 0, nil
	default:
		return 0, nil
	}
}

func countLicenseQuotaRows(dest any) (uint64, error) {
	if DB == nil {
		return 0, nil
	}
	var count int64
	err := DB.Model(dest).Count(&count).Error
	return uint64(count), err
}

// licenseQuotaWarnings remembers which unset quotas were already reported so a
// request loop cannot flood the log.
var licenseQuotaWarnings sync.Map

func warnLicenseQuotaUnset(name string) {
	if _, loaded := licenseQuotaWarnings.LoadOrStore(name, struct{}{}); loaded {
		return
	}
	if Logger != nil {
		Logger.Warnf("license quota %q is not set: no limit is enforced", name)
	}
}

// freeTierQuotas returns the configured quotas of the Free tier: commercial
// mode is on but no valid license is present. Only positive, known entries
// apply; zero means unset (no limit), never "zero allowed". Tariff numbers are
// deployment policy, never hard-coded.
func freeTierQuotas() map[string]uint64 {
	quotas := map[string]uint64{}
	if Config == nil {
		return quotas
	}
	for name, value := range Config.License.FreeQuotas {
		if model.IsKnownLicenseQuota(name) && value > 0 {
			quotas[name] = value
		}
	}
	return quotas
}
