package service

import (
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// This file is the status/usage subset of the commercial layer needed by
// LicenseService.Status and the entitlement evaluation. The enforcement half
// (feature gates, quota checks and their HTTP policy) is a separate package.

// ManagedDeviceCount counts centrally managed devices under the current peer
// model: a peer row assigned to an account or to a device group whose
// registration is not confirmed gone. It is the single counting seam for the
// managed_devices quota.
//
// Device Management v1.4 is already reflected here: match_state and
// assignment_state describe how a row was matched to HBBS and how its owner
// was established, while an actually assigned row (user_id or group_id set)
// is what the quota counts, except registration_gone rows: they keep their
// metadata and history but do not consume quota. Anonymous HBBS registrations
// are never rows of this table, so they never count as managed licensed
// devices.
func ManagedDeviceCount(db *gorm.DB) (int64, error) {
	if db == nil {
		return 0, nil
	}
	var count int64
	err := db.Model(&model.Peer{}).
		Where("(user_id > 0 OR group_id > 0) AND match_state <> ?", model.PeerMatchStateRegistrationGone).
		Count(&count).Error
	return count, err
}

// AssignedDeviceCount counts devices assigned to an account, excluding rows
// whose registration is confirmed gone. It is the conservative meaning of the
// assignments quota: any stored owner counts, while the Device Management
// assignment_state remains the permission model (an unverified legacy owner
// is not a permission but still occupies a slot).
func AssignedDeviceCount(db *gorm.DB) (int64, error) {
	if db == nil {
		return 0, nil
	}
	var count int64
	err := db.Model(&model.Peer{}).
		Where("user_id > 0 AND match_state <> ?", model.PeerMatchStateRegistrationGone).
		Count(&count).Error
	return count, err
}

// QuotaUsage returns the current usage of one quota. An unknown quota, or
// relay_channels (a concurrent-pair cap enforced by HBBR, not a row count),
// reports zero.
func (s *LicenseService) QuotaUsage(name string) (uint64, error) {
	return quotaUsageForDB(DB, name)
}

// QuotaUsageTx returns the current usage of one quota counted through db, so
// a caller inside a transaction stays on that transaction. A nil db reports
// zero usage.
func (s *LicenseService) QuotaUsageTx(db *gorm.DB, name string) (uint64, error) {
	return quotaUsageForDB(db, name)
}

func quotaUsageForDB(db *gorm.DB, name string) (uint64, error) {
	switch name {
	case model.LicenseQuotaUsers:
		return countLicenseQuotaRows(db, &model.User{})
	case model.LicenseQuotaManagedDevices:
		count, err := ManagedDeviceCount(db)
		return uint64(count), err
	case model.LicenseQuotaAddressBookEntries:
		return countLicenseQuotaRows(db, &model.AddressBook{})
	case model.LicenseQuotaAssignments:
		count, err := AssignedDeviceCount(db)
		return uint64(count), err
	case model.LicenseQuotaRelayChannels:
		// A concurrent relay pair cap, not a row count: HBBR enforces it from
		// the admission context, so the API reports no usage.
		return 0, nil
	default:
		return 0, nil
	}
}

func countLicenseQuotaRows(db *gorm.DB, dest any) (uint64, error) {
	if db == nil {
		return 0, nil
	}
	var count int64
	err := db.Model(dest).Count(&count).Error
	return uint64(count), err
}

// freeTierQuotas returns the configured quotas of the Free tier: commercial
// mode is on but no valid license is present. Only positive, known entries
// apply; zero means unset (no limit), never "zero allowed". relay_channels is
// the documented exception: zero/unset falls back to license.relay.free-channels
// (see freeRelayChannels), which is itself 0 = no cap. Tariff numbers are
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

// maxRelayChannels bounds a concurrent outgoing relay pair cap.
const maxRelayChannels = 1_000_000

// freeRelayChannels resolves the Free per-user concurrent relay pair cap: the
// explicit Free quota map entry (`license.free-quotas.relay_channels`) when
// positive, otherwise the configured relay default
// (`license.relay.free-channels`). It deliberately never reads a Pro license's
// signed quota: a requester evaluated as Free - including a Pro license whose
// scope is unusable - is capped by the Free policy only.
func freeRelayChannels() uint64 {
	channels := uint64(0)
	if Config != nil {
		channels = Config.License.Relay.FreeChannels
	}
	if limit := freeTierQuotas()[model.LicenseQuotaRelayChannels]; limit > 0 {
		channels = limit
	}
	return channels
}

// boundedRelayChannels clamps a signed quota to the wire bound. Zero (unset)
// stays zero = no commercial cap; an oversized value keeps the strongest
// representable cap instead of silently becoming unlimited.
func boundedRelayChannels(value uint64) uint64 {
	if value == 0 {
		return 0
	}
	if value > maxRelayChannels {
		return maxRelayChannels
	}
	return value
}
