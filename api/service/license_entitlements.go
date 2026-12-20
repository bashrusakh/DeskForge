package service

import (
	"errors"
	"fmt"
	"sort"
	"sync"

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
		// Relay channels are a concurrent-pair cap enforced by HBBR from the
		// relay admission context, not a count of API rows; there is nothing
		// to check against a stored usage here.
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

// licenseQuotaWarnings remembers which unset quotas were already reported so a
// request loop cannot flood the log.
var licenseQuotaWarnings sync.Map

func warnLicenseQuotaUnset(name string) {
	if _, loaded := licenseQuotaWarnings.LoadOrStore(name, struct{}{}); loaded {
		return
	}
	if Logger != nil {
		Logger.Warn("license quota is not set: no limit is enforced", "quota", name)
	}
}

// freeQuotaProblems names every configured Free-tier quota entry that cannot
// take effect: an unknown name is ignored by the evaluator, and a zero value
// enforces no limit. relay_channels is the documented exception: zero falls
// back to license.relay.free-channels. Messages are stable and sorted so a
// startup log is reproducible.
func freeQuotaProblems(quotas map[string]uint64) []string {
	names := make([]string, 0, len(quotas))
	for name := range quotas {
		names = append(names, name)
	}
	sort.Strings(names)
	problems := make([]string, 0, len(names))
	for _, name := range names {
		switch {
		case !model.IsKnownLicenseQuota(name):
			problems = append(problems, fmt.Sprintf("unknown license free quota %q is ignored", name))
		case name == model.LicenseQuotaRelayChannels && quotas[name] == 0:
			problems = append(problems, "license free quota \"relay_channels\" is 0: using license.relay.free-channels")
		case quotas[name] == 0:
			problems = append(problems, fmt.Sprintf("license free quota %q is 0: no limit is enforced", name))
		}
	}
	return problems
}

// WarnFreeQuotaConfig reports unusable Free-tier quota entries once at
// startup, so an unknown name or a zero limit is visible instead of silently
// ignored.
func WarnFreeQuotaConfig() {
	if Config == nil || Logger == nil {
		return
	}
	for _, problem := range freeQuotaProblems(Config.License.FreeQuotas) {
		Logger.Warn(problem)
	}
}
