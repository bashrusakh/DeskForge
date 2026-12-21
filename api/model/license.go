package model

import (
	"encoding/json"
	"sort"
)

// Activation profiles. "off" is the default and preserves the behavior of an
// existing self-hosted installation: every feature is available and no quota
// applies.
const (
	LicenseProfileOff        = "off"
	LicenseProfileSelfHosted = "self_hosted"
	LicenseProfileCloud      = "cloud"
)

// LicenseScopeSelfHosted identifies a self-hosted installation license.
// LicenseScopeCloud identifies a cloud account license.
const (
	LicenseScopeSelfHosted = "self_hosted"
	LicenseScopeCloud      = "cloud"
)

// License states. The stored state is a snapshot for operators; entitlement
// evaluation always recomputes the effective state from the stored license
// fields, the clock and the activation profile, and never grants Pro from a
// stored state alone.
const (
	LicenseStateNotActivated  = "not_activated"
	LicenseStateValid         = "valid"
	LicenseStateGrace         = "grace"
	LicenseStateExpired       = "expired"
	LicenseStateInvalid       = "invalid"
	LicenseStateRevoked       = "revoked"
	LicenseStateClockRollback = "clock_rollback"
)

// License source values.
const (
	LicenseSourceOfflineFile = "offline_file"
	LicenseSourceCloud       = "cloud"
)

// Bounded commercial feature vocabulary (v1). A license may only grant ids from
// this set; an artifact carrying anything else is rejected rather than
// partially applied. The router feature policy and the service entitlement
// checks consume this set, so an unknown id is never granted.
const (
	LicenseFeatureSSO                  = "sso"
	LicenseFeatureLDAP                 = "ldap"
	LicenseFeatureAudit                = "audit"
	LicenseFeatureWebClient            = "web_client"
	LicenseFeatureCustomClientBuilder  = "custom_client_builder"
	LicenseFeatureAddressBook          = "address_book"
	LicenseFeatureDeviceGroups         = "device_groups"
	LicenseFeatureAPITokens            = "api_tokens"
	LicenseFeatureMultiUser            = "multi_user"
	LicenseFeatureConcurrentRelayLimit = "concurrent_relay_limit"
	LicenseFeatureRelayBandwidthLimit  = "relay_bandwidth_limit"
)

// Bounded quota vocabulary (v1). A zero value means "unset", never "zero
// allowed": the entry is dropped from the effective quota map.
const (
	LicenseQuotaUsers              = "users"
	LicenseQuotaManagedDevices     = "managed_devices"
	LicenseQuotaRelayChannels      = "relay_channels"
	LicenseQuotaAddressBookEntries = "address_book_entries"
	LicenseQuotaAssignments        = "assignments"
)

var knownLicenseFeatures = map[string]struct{}{
	LicenseFeatureSSO:                  {},
	LicenseFeatureLDAP:                 {},
	LicenseFeatureAudit:                {},
	LicenseFeatureWebClient:            {},
	LicenseFeatureCustomClientBuilder:  {},
	LicenseFeatureAddressBook:          {},
	LicenseFeatureDeviceGroups:         {},
	LicenseFeatureAPITokens:            {},
	LicenseFeatureMultiUser:            {},
	LicenseFeatureConcurrentRelayLimit: {},
	LicenseFeatureRelayBandwidthLimit:  {},
}

var knownLicenseQuotas = map[string]struct{}{
	LicenseQuotaUsers:              {},
	LicenseQuotaManagedDevices:     {},
	LicenseQuotaRelayChannels:      {},
	LicenseQuotaAddressBookEntries: {},
	LicenseQuotaAssignments:        {},
}

// LicenseFeatureIDs returns the bounded feature vocabulary in stable order.
func LicenseFeatureIDs() []string {
	ids := make([]string, 0, len(knownLicenseFeatures))
	for id := range knownLicenseFeatures {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// LicenseQuotaNames returns the bounded quota vocabulary in stable order.
func LicenseQuotaNames() []string {
	names := make([]string, 0, len(knownLicenseQuotas))
	for name := range knownLicenseQuotas {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// IsKnownLicenseFeature reports whether id belongs to the bounded v1 set.
func IsKnownLicenseFeature(id string) bool {
	_, ok := knownLicenseFeatures[id]
	return ok
}

// IsKnownLicenseQuota reports whether name belongs to the bounded v1 set.
func IsKnownLicenseQuota(name string) bool {
	_, ok := knownLicenseQuotas[name]
	return ok
}

// License is the single applied license row. It stores only the fields needed
// for evaluation and audit - never the artifact file, its signature or the
// public keys. LastSeenAt is the monotonic UTC watermark: the greatest system
// time ever observed while this row existed.
type License struct {
	IdModel
	LicenseId       string `json:"license_id" gorm:"size:128;not null;default:'';index"`
	ScopeType       string `json:"scope_type" gorm:"size:32;not null;default:''"`
	ScopeIdentifier string `json:"scope_identifier" gorm:"size:255;not null;default:''"`
	// Features is a JSON array of granted feature ids from the bounded set.
	Features string `json:"features" gorm:"type:text"`
	// Quotas is a JSON object of quota name to positive limit. Zero-valued
	// entries are never stored: zero means "unset", not a limit.
	Quotas        string `json:"quotas" gorm:"type:text"`
	State         string `json:"state" gorm:"size:32;not null;default:'not_activated'"`
	IssuedAt      int64  `json:"issued_at" gorm:"not null;default:0"`
	NotBefore     int64  `json:"not_before" gorm:"not null;default:0"`
	ExpiresAt     int64  `json:"expires_at" gorm:"not null;default:0"`
	PolicyVersion string `json:"policy_version" gorm:"size:64;not null;default:''"`
	Source        string `json:"source" gorm:"size:32;not null;default:''"`
	// ArtifactHash is the hex SHA-256 of the exact signed payload bytes. It
	// identifies the applied artifact without storing it.
	ArtifactHash string `json:"artifact_hash" gorm:"size:64;not null;default:''"`
	ImportedAt   int64  `json:"imported_at" gorm:"not null;default:0"`
	// LastSeenAt is the persisted clock watermark: the greatest system time
	// observed while this row existed, clamped to a plausible bound derived
	// from the license lifetime so a forward clock error cannot lock the
	// installation out for years.
	LastSeenAt int64 `json:"last_seen_at" gorm:"not null;default:0"`
	// RevokedAt is non-zero for a locally revoked license. Revocation is
	// checked before any validity window, so a revoked row can never evaluate
	// as Pro.
	RevokedAt int64 `json:"revoked_at" gorm:"not null;default:0"`
	TimeModel
}

// FeatureIDs decodes the stored granted feature list.
func (l *License) FeatureIDs() []string {
	ids := []string{}
	if l == nil || l.Features == "" {
		return ids
	}
	_ = json.Unmarshal([]byte(l.Features), &ids)
	return ids
}

// QuotaValues decodes the stored quota map. A malformed stored value returns
// the decode error instead of an empty map: an empty map would silently remove
// every limit, so callers must fail closed rather than treat corruption as
// "no quotas".
func (l *License) QuotaValues() (map[string]uint64, error) {
	quotas := map[string]uint64{}
	if l == nil || l.Quotas == "" {
		return quotas, nil
	}
	if err := json.Unmarshal([]byte(l.Quotas), &quotas); err != nil {
		return nil, err
	}
	return quotas, nil
}

// LicenseActivation persists the explicit activation profile. One row is
// expected; the zero value of a missing row is the "off" profile.
type LicenseActivation struct {
	IdModel
	Profile string `json:"profile" gorm:"size:32;not null;default:'off'"`
	TimeModel
}

// LicenseScope is the signed scope of a license artifact.
type LicenseScope struct {
	Type       string `json:"type"`
	Identifier string `json:"identifier"`
}

// LicensePayload is the signed part of an offline license artifact. Field
// names are part of the file format; see docs/DEPLOYMENT.md.
type LicensePayload struct {
	Version       int               `json:"version"`
	LicenseId     string            `json:"license_id"`
	Scope         LicenseScope      `json:"scope"`
	Features      []string          `json:"features"`
	Quotas        map[string]uint64 `json:"quotas"`
	IssuedAt      int64             `json:"issued_at"`
	NotBefore     int64             `json:"not_before"`
	ExpiresAt     int64             `json:"expires_at"`
	PolicyVersion string            `json:"policy_version"`
}
