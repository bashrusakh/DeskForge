package service

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

// LicenseGracePeriod is how long Pro stays available after normal expiry.
// During grace the tariff features and quotas still apply; after it the
// installation falls back to Free.
const LicenseGracePeriod = 14 * 24 * time.Hour

// LicenseGracePeriodSeconds is LicenseGracePeriod in Unix seconds.
const LicenseGracePeriodSeconds int64 = int64(LicenseGracePeriod / time.Second)

const licenseDaySeconds int64 = 24 * 60 * 60

// Expiry notification thresholds in days before expiry, most urgent last.
var licenseExpiryWarningThresholds = []int64{1, 3, 7, 14}

// Grace notification thresholds in days of remaining grace.
var licenseGraceWarningThresholds = []int64{1, 3, 7}

// Additional safe errors of the license lifecycle.
var (
	ErrLicenseProfileInvalid = &LicenseArtifactError{Code: "invalid_profile", Message: "activation profile is invalid"}
	ErrLicenseProfileConfirm = &LicenseArtifactError{Code: "confirmation_required", Message: "activation profile change requires confirmation"}
	ErrLicenseScopeMismatch  = &LicenseArtifactError{Code: "scope_mismatch", Message: "license scope does not match the activation profile"}
	ErrLicenseRevokeConfirm  = &LicenseArtifactError{Code: "confirmation_required", Message: "license revocation requires confirmation"}
	ErrLicenseNotApplied     = &LicenseArtifactError{Code: "no_license", Message: "no license is applied"}
	ErrLicenseKeyConfig      = &LicenseArtifactError{Code: "public_key_config", Message: "license public key configuration is invalid"}
	ErrLicenseResetConfirm   = &LicenseArtifactError{Code: "confirmation_required", Message: "clock watermark reset requires confirmation"}
)

// LicenseWarning is a bounded, informational notification derived from the
// evaluated state. It carries no license content.
type LicenseWarning struct {
	Code      string `json:"code"`
	Severity  string `json:"severity"` // info | warning | error
	DaysLeft  int64  `json:"days_left"`
	Threshold int64  `json:"threshold,omitempty"`
}

// Entitlements is the evaluated commercial capability set: one pure function
// of the stored license, the activation profile and the clock. When the
// profile is off, Features contains every known feature and Quotas is empty,
// preserving an existing installation's behavior.
type Entitlements struct {
	Profile     string            `json:"profile"`
	Enforced    bool              `json:"enforced"`
	State       string            `json:"state"`
	StateReason string            `json:"state_reason"`
	Pro         bool              `json:"pro"`
	Features    map[string]bool   `json:"features"`
	Quotas      map[string]uint64 `json:"quotas"`
	ExpiresAt   int64             `json:"expires_at"`
	GraceUntil  int64             `json:"grace_until"`
	Warnings    []LicenseWarning  `json:"warnings"`
}

// LicenseRelayCaps is the effective commercial relay context, read-only in
// the admin status. Zero means that dimension has no cap. FreeChannels is the
// resolved Free per-user cap (an explicit Free quota entry overrides
// license.relay.free-channels); the Pro channel cap, when the license grants
// one, is in the quotas map.
type LicenseRelayCaps struct {
	FreeChannels      uint64  `json:"free_channels"`
	FreeBandwidthMbps float64 `json:"free_bandwidth_mbps"`
	ProBandwidthMbps  float64 `json:"pro_bandwidth_mbps"`
}

// LicenseStatus is the secret-free admin view returned by the API: no
// signature, no artifact file, no public keys.
type LicenseStatus struct {
	Profile     string   `json:"profile"`
	Enforced    bool     `json:"enforced"`
	State       string   `json:"state"`
	StateReason string   `json:"state_reason"`
	Pro         bool     `json:"pro"`
	Features    []string `json:"features"`
	// DeniedFeatures are the known features the effective entitlements do not
	// include. It is empty with the profile off and lets the UI show what a
	// downgrade removed without inventing a marketing screen.
	DeniedFeatures []string          `json:"denied_features"`
	Quotas         map[string]uint64 `json:"quotas"`
	// Usage is the current usage of every quota that has an effective limit,
	// and OverQuota names those already above it. Over-quota state blocks only
	// new operations: existing rows stay listable and manageable.
	Usage                map[string]uint64 `json:"usage"`
	OverQuota            []string          `json:"over_quota"`
	ScopeType            string            `json:"scope_type"`
	ScopeIdentifier      string            `json:"scope_identifier"`
	LicenseId            string            `json:"license_id"`
	IssuedAt             int64             `json:"issued_at"`
	NotBefore            int64             `json:"not_before"`
	ExpiresAt            int64             `json:"expires_at"`
	GraceUntil           int64             `json:"grace_until"`
	PolicyVersion        string            `json:"policy_version"`
	Source               string            `json:"source"`
	ArtifactHash         string            `json:"artifact_hash"`
	ImportedAt           int64             `json:"imported_at"`
	LastSeenAt           int64             `json:"last_seen_at"`
	Warnings             []LicenseWarning  `json:"warnings"`
	PublicKeysConfigured int               `json:"public_keys_configured"`
	GracePeriodSeconds   int64             `json:"grace_period_seconds"`
	Now                  int64             `json:"now"`
	RelayCaps            LicenseRelayCaps  `json:"relay_caps"`
}

// licenseSnapshot is the cached stored input of the evaluation. It is
// immutable once published; writers invalidate it instead of mutating it, so
// concurrent readers need only a read lock.
type licenseSnapshot struct {
	profile   string
	license   *model.License
	watermark int64
}

// LicenseService owns offline license verification, the activation profile,
// the lifecycle state and entitlement evaluation.
//
// The database is the only source of truth: the in-memory snapshot is a
// derived cache that a restart rebuilds from stored fields (Recover), and the
// evaluated state is always recomputed from those fields rather than trusted
// from the stored State column. Evaluation never writes to the database.
type LicenseService struct {
	// Now is injectable for tests. Nil selects time.Now.
	Now func() time.Time

	mu   sync.RWMutex
	snap *licenseSnapshot

	// writeMu serializes import/profile/revoke/recover so read-modify-write
	// cycles over the single license row cannot interleave.
	writeMu sync.Mutex

	// warningMu guards lastWarnings, the fingerprint of the last logged
	// warning set, so startup and state changes log each warning once.
	warningMu    sync.Mutex
	lastWarnings string
}

func (s *LicenseService) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *LicenseService) clockSkew() time.Duration {
	if Config != nil {
		return Config.License.EffectiveClockSkew()
	}
	return config.DefaultLicenseClockSkew
}

// Entitlements evaluates the current capability set. It is safe for
// concurrent use and performs at most one database read (the cached snapshot
// load), never a write.
func (s *LicenseService) Entitlements() Entitlements {
	return s.entitlements(context.Background())
}

// EntitlementsContext is Entitlements bounded by ctx: a first-use snapshot
// load is issued on the context, so a request deadline cancels a stalled
// database read. A cached snapshot performs no read. Waiting for another
// goroutine's in-progress load is not cancellable (the cache lock has no
// context form), but every read this call starts is.
func (s *LicenseService) EntitlementsContext(ctx context.Context) Entitlements {
	return s.entitlements(ctx)
}

func (s *LicenseService) entitlements(ctx context.Context) Entitlements {
	return evaluateLicenseEntitlements(s.snapshotContext(ctx), s.now(), s.clockSkew())
}

// RelayScope is the bounded opaque identity of the applied license, used as
// the relay channel scope in the admission context. It is a short prefix of
// the non-secret artifact hash: stable while the same license is applied and
// different after a renewal, so HBBR's in-memory counters of an old license
// never charge a new one. It is a counter key, not an authorization, and it
// carries no license content. Empty when no license (or no hash) is applied.
func (s *LicenseService) RelayScope() string {
	if s == nil {
		return ""
	}
	snap := s.snapshot()
	if snap.license == nil || snap.license.ArtifactHash == "" {
		return ""
	}
	hash := snap.license.ArtifactHash
	if len(hash) > 16 {
		hash = hash[:16]
	}
	return "license:" + hash
}

// Status assembles the secret-free admin status view.
func (s *LicenseService) Status() LicenseStatus {
	snap := s.snapshot()
	ent := evaluateLicenseEntitlements(snap, s.now(), s.clockSkew())
	status := LicenseStatus{
		Profile:            ent.Profile,
		Enforced:           ent.Enforced,
		State:              ent.State,
		StateReason:        ent.StateReason,
		Pro:                ent.Pro,
		Features:           SortedLicenseFeatureIDs(ent.Features),
		DeniedFeatures:     DeniedLicenseFeatureIDs(ent.Features),
		Quotas:             ent.Quotas,
		Usage:              map[string]uint64{},
		OverQuota:          []string{},
		ExpiresAt:          ent.ExpiresAt,
		GraceUntil:         ent.GraceUntil,
		Warnings:           ent.Warnings,
		GracePeriodSeconds: LicenseGracePeriodSeconds,
		Now:                s.now().Unix(),
	}
	// Usage is informational: a counting failure must not hide the license
	// page, and an unknown usage is simply not reported.
	for _, name := range model.LicenseQuotaNames() {
		limit, ok := ent.Quota(name)
		if !ok {
			continue
		}
		if name == model.LicenseQuotaRelayChannels {
			// A concurrent-pair cap carried to HBBR's admission context, not a
			// row count: there is no API-side usage to display.
			continue
		}
		used, err := s.QuotaUsage(name)
		if err != nil {
			if Logger != nil {
				Logger.Warn("license quota usage is unavailable", "quota", name, "error", err)
			}
			continue
		}
		status.Usage[name] = used
		if used > limit {
			status.OverQuota = append(status.OverQuota, name)
		}
	}
	if Config != nil {
		status.PublicKeysConfigured = len(Config.License.PublicKeyStrings())
		status.RelayCaps = LicenseRelayCaps{
			FreeChannels:      boundedRelayChannels(freeRelayChannels()),
			FreeBandwidthMbps: Config.License.Relay.FreeBandwidthMbps,
			ProBandwidthMbps:  Config.License.Relay.ProBandwidthMbps,
		}
	}
	// Password login can be disabled, leaving SSO as the only login entry.
	// SSO sign-in is never gated by the tariff, so a missing sso feature only
	// limits SSO administration: say so instead of letting an activation or a
	// downgrade look like a lockout.
	if Config != nil && Config.App.DisablePwdLogin && !ent.FeatureEnabled(model.LicenseFeatureSSO) {
		status.Warnings = append(status.Warnings, LicenseWarning{Code: "sso_login_entry", Severity: "warning"})
	}
	if lic := snap.license; lic != nil {
		status.ScopeType = lic.ScopeType
		status.ScopeIdentifier = lic.ScopeIdentifier
		status.LicenseId = lic.LicenseId
		status.IssuedAt = lic.IssuedAt
		status.NotBefore = lic.NotBefore
		status.ExpiresAt = lic.ExpiresAt
		if lic.ExpiresAt > 0 && lic.ExpiresAt <= maxLicenseUnixTime {
			status.GraceUntil = lic.ExpiresAt + LicenseGracePeriodSeconds
		}
		status.PolicyVersion = lic.PolicyVersion
		status.Source = lic.Source
		status.ArtifactHash = lic.ArtifactHash
		status.ImportedAt = lic.ImportedAt
		status.LastSeenAt = lic.LastSeenAt
	}
	return status
}

// FeatureEnabled reports whether a bounded feature id is available under the
// current entitlements. Unknown ids are never granted.
func (e Entitlements) FeatureEnabled(id string) bool {
	if !model.IsKnownLicenseFeature(id) {
		return false
	}
	if !e.Enforced {
		return true
	}
	return e.Pro && e.Features[id]
}

// Quota returns one effective quota. ok is false when the quota is unset,
// which is not a limit.
func (e Entitlements) Quota(name string) (uint64, bool) {
	value, ok := e.Quotas[name]
	return value, ok && value > 0
}

// evaluateLicenseEntitlements is the pure state machine:
//
//	profile off        -> unrestricted, no Pro requirement
//	no license         -> not_activated
//	revoked            -> revoked
//	clock rollback     -> clock_rollback (never Pro, even inside grace)
//	scope mismatch     -> invalid
//	bad claims         -> invalid
//	not_before in future -> invalid
//	now > expiry + 14d -> expired
//	now > expiry       -> grace (Pro, features and quotas still apply)
//	otherwise          -> valid
func evaluateLicenseEntitlements(snap *licenseSnapshot, now time.Time, skew time.Duration) Entitlements {
	nowUnix := now.Unix()
	ent := Entitlements{
		Profile:  snap.profile,
		Features: map[string]bool{},
		Quotas:   map[string]uint64{},
		Warnings: []LicenseWarning{},
	}
	profile, ok := normalizeLicenseProfile(snap.profile)
	if !ok {
		// A corrupted/unknown persisted profile must never fall back to the
		// unrestricted default. Quotas fail closed too: the Free-tier limits
		// apply instead of "no limit" (an unset free quota still means no
		// limit, exactly as on the Free tier).
		ent.Enforced = true
		ent.State = model.LicenseStateInvalid
		ent.StateReason = "unknown_profile"
		ent.Quotas = freeTierQuotas()
		ent.Warnings = append(ent.Warnings, LicenseWarning{Code: "license_profile_unknown", Severity: "error"})
		return ent
	}
	ent.Profile = profile

	state, reason := licenseState(snap.license, profile, nowUnix, snap.watermark, skew)
	ent.State = state
	ent.StateReason = reason
	ent.ExpiresAt = licenseExpiresAt(snap.license)
	if ent.ExpiresAt > 0 {
		ent.GraceUntil = ent.ExpiresAt + LicenseGracePeriodSeconds
	}
	ent.Warnings = licenseWarnings(state, ent.ExpiresAt, nowUnix)

	if profile == model.LicenseProfileOff {
		// Commercial mode is off: preserve the existing installation.
		ent.Features = allKnownLicenseFeatures()
		ent.Warnings = []LicenseWarning{}
		return ent
	}
	ent.Enforced = true
	if state == model.LicenseStateValid || state == model.LicenseStateGrace {
		quotas, err := snap.license.QuotaValues()
		if err != nil {
			// Corrupt stored quotas must never drop every limit: an
			// undecodable license is treated as invalid (no Pro, no granted
			// features) and the Free-tier quotas apply instead.
			if Logger != nil {
				Logger.Error("license quotas are unreadable; treating the license as invalid", "error", err)
			}
			ent.State = model.LicenseStateInvalid
			ent.StateReason = "invalid_quotas"
			ent.Pro = false
			ent.Quotas = freeTierQuotas()
			ent.Warnings = append(ent.Warnings, LicenseWarning{Code: "license_quotas_invalid", Severity: "error"})
			return ent
		}
		ent.Pro = true
		for _, id := range snap.license.FeatureIDs() {
			if model.IsKnownLicenseFeature(id) {
				ent.Features[id] = true
			}
		}
		for name, value := range quotas {
			// Zero is "unset", never a limit.
			if model.IsKnownLicenseQuota(name) && value > 0 {
				ent.Quotas[name] = value
			}
		}
	} else {
		// The Free tier: commercial mode is on without a valid license. Basic
		// address-book entries and device assignment stay available subject to
		// the configured free quotas; Pro configuration, audit views, SSO/LDAP,
		// web client, custom builder, API tokens and multi-user administration
		// are not included.
		ent.Quotas = freeTierQuotas()
	}
	return ent
}

func allKnownLicenseFeatures() map[string]bool {
	features := make(map[string]bool)
	for _, id := range model.LicenseFeatureIDs() {
		features[id] = true
	}
	return features
}

// normalizeLicenseProfile maps a stored profile to the bounded set. Unknown
// values report ok=false so callers fail closed.
func normalizeLicenseProfile(profile string) (string, bool) {
	switch profile {
	case "", model.LicenseProfileOff:
		return model.LicenseProfileOff, true
	case model.LicenseProfileSelfHosted:
		return model.LicenseProfileSelfHosted, true
	case model.LicenseProfileCloud:
		return model.LicenseProfileCloud, true
	default:
		return profile, false
	}
}

func licenseExpiresAt(lic *model.License) int64 {
	if lic == nil {
		return 0
	}
	return lic.ExpiresAt
}

// licenseWatermarkBound returns the greatest clock watermark that can still
// matter for lic: once now is past expires_at + grace the license is expired
// anyway, so a larger watermark adds no rollback detection and only turns a
// forward clock error into a lockout that can last for years.
func licenseWatermarkBound(lic *model.License, skew time.Duration) (int64, bool) {
	if lic == nil || lic.ExpiresAt <= 0 || lic.ExpiresAt > maxLicenseUnixTime {
		return 0, false
	}
	return lic.ExpiresAt + LicenseGracePeriodSeconds + int64(skew/time.Second), true
}

// boundedLicenseWatermark raises previous with now, then clamps the result to
// the plausible bound of lic (see licenseWatermarkBound). It is the only place
// that decides which watermark may be persisted or evaluated.
func boundedLicenseWatermark(now, previous int64, lic *model.License, skew time.Duration) int64 {
	watermark := previous
	if now > watermark {
		watermark = now
	}
	if bound, ok := licenseWatermarkBound(lic, skew); ok && watermark > bound {
		watermark = bound
	}
	return watermark
}

// licenseState derives the effective state. The stored State column is never
// an input: a stale or forged stored state cannot grant Pro.
func licenseState(lic *model.License, profile string, nowUnix, watermark int64, skew time.Duration) (string, string) {
	if lic == nil {
		return model.LicenseStateNotActivated, "no_license"
	}
	if lic.RevokedAt > 0 {
		return model.LicenseStateRevoked, "revoked"
	}
	skewSeconds := int64(skew / time.Second)
	if watermark > 0 && nowUnix < watermark-skewSeconds {
		// A detected rollback always wins over a grace window.
		return model.LicenseStateClockRollback, "clock_rollback"
	}
	if profile != model.LicenseProfileOff && lic.ScopeType != profile {
		return model.LicenseStateInvalid, "scope_mismatch"
	}
	if lic.ExpiresAt <= 0 || lic.ExpiresAt > maxLicenseUnixTime ||
		lic.NotBefore > lic.ExpiresAt || lic.NotBefore < 0 {
		return model.LicenseStateInvalid, "invalid_claims"
	}
	if nowUnix < lic.NotBefore {
		return model.LicenseStateInvalid, "not_yet_valid"
	}
	if nowUnix > lic.ExpiresAt+LicenseGracePeriodSeconds {
		return model.LicenseStateExpired, "license_expired"
	}
	if nowUnix > lic.ExpiresAt {
		return model.LicenseStateGrace, "grace_period"
	}
	return model.LicenseStateValid, "license_valid"
}

// licenseWarnings derives bounded notifications. Thresholds are documented in
// docs/DEPLOYMENT.md; the most urgent crossed threshold is reported.
func licenseWarnings(state string, expiresAt, nowUnix int64) []LicenseWarning {
	switch state {
	case model.LicenseStateValid:
		daysLeft := secondsToDays(expiresAt - nowUnix)
		if threshold, ok := crossedThreshold(daysLeft, licenseExpiryWarningThresholds); ok {
			return []LicenseWarning{{Code: "license_expiring", Severity: "warning", DaysLeft: daysLeft, Threshold: threshold}}
		}
	case model.LicenseStateGrace:
		daysLeft := secondsToDays(expiresAt + LicenseGracePeriodSeconds - nowUnix)
		if threshold, ok := crossedThreshold(daysLeft, licenseGraceWarningThresholds); ok {
			return []LicenseWarning{{Code: "license_grace", Severity: "error", DaysLeft: daysLeft, Threshold: threshold}}
		}
		return []LicenseWarning{{Code: "license_grace", Severity: "error", DaysLeft: daysLeft}}
	case model.LicenseStateExpired:
		return []LicenseWarning{{Code: "license_expired", Severity: "error"}}
	case model.LicenseStateRevoked:
		return []LicenseWarning{{Code: "license_revoked", Severity: "error"}}
	case model.LicenseStateClockRollback:
		return []LicenseWarning{{Code: "clock_rollback", Severity: "error"}}
	case model.LicenseStateInvalid:
		return []LicenseWarning{{Code: "license_invalid", Severity: "error"}}
	case model.LicenseStateNotActivated:
		return []LicenseWarning{{Code: "license_not_activated", Severity: "warning"}}
	}
	return []LicenseWarning{}
}

// secondsToDays rounds a positive second count up to whole days.
func secondsToDays(seconds int64) int64 {
	if seconds <= 0 {
		return 0
	}
	return (seconds + licenseDaySeconds - 1) / licenseDaySeconds
}

// crossedThreshold returns the most urgent threshold the remaining days have
// crossed.
func crossedThreshold(daysLeft int64, thresholds []int64) (int64, bool) {
	for _, threshold := range thresholds {
		if daysLeft <= threshold {
			return threshold, true
		}
	}
	return 0, false
}

// logWarnings emits the evaluated license warnings once per distinct set.
// Startup (Recover) and the state-changing lifecycle operations call it; the
// per-request evaluation path deliberately does not, so a request flood never
// repeats them. The fingerprint is the throttle: an unchanged warning set is
// logged once per process, and a changed one logs again.
func (s *LicenseService) logWarnings(ent Entitlements) {
	if s == nil {
		return
	}
	var fingerprint strings.Builder
	for _, warning := range ent.Warnings {
		fmt.Fprintf(&fingerprint, "%s|%s|%d|%d;", warning.Code, warning.Severity, warning.DaysLeft, warning.Threshold)
	}
	s.warningMu.Lock()
	changed := fingerprint.String() != s.lastWarnings
	s.lastWarnings = fingerprint.String()
	s.warningMu.Unlock()
	if !changed || Logger == nil {
		return
	}
	for _, warning := range ent.Warnings {
		Logger.Warn("license warning",
			"code", warning.Code, "severity", warning.Severity,
			"days_left", warning.DaysLeft, "threshold", warning.Threshold)
	}
}

// snapshot returns the cached stored input, loading it on first use.
func (s *LicenseService) snapshot() *licenseSnapshot {
	return s.snapshotContext(context.Background())
}

// snapshotContext returns the cached stored input, loading it on first use
// with ctx bounding the database read.
func (s *LicenseService) snapshotContext(ctx context.Context) *licenseSnapshot {
	s.mu.RLock()
	snap := s.snap
	s.mu.RUnlock()
	if snap != nil {
		return snap
	}
	return s.reloadContext(ctx)
}

// reload loads the snapshot once. A load failure is not cached: it fails
// closed for the current call and retries on the next one.
func (s *LicenseService) reloadContext(ctx context.Context) *licenseSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snap != nil {
		return s.snap
	}
	snap, err := s.loadContext(ctx)
	if err != nil {
		if Logger != nil {
			Logger.Error("license state is unavailable", "error", err)
		}
		return &licenseSnapshot{profile: model.LicenseProfileSelfHosted}
	}
	s.snap = snap
	return snap
}

// load reads the activation profile and the applied license from the
// database.
func (s *LicenseService) load() (*licenseSnapshot, error) {
	return s.loadContext(context.Background())
}

// loadContext reads the activation profile and the applied license from the
// database on ctx, so a caller with a request deadline bounds both lookups.
func (s *LicenseService) loadContext(ctx context.Context) (*licenseSnapshot, error) {
	snap := &licenseSnapshot{profile: model.LicenseProfileOff}
	db := DB.WithContext(ctx)
	var activation model.LicenseActivation
	switch err := db.Order("id asc").First(&activation).Error; {
	case err == nil:
		snap.profile = activation.Profile
	case errors.Is(err, gorm.ErrRecordNotFound):
	default:
		return nil, err
	}
	var lic model.License
	switch err := db.Order("id asc").First(&lic).Error; {
	case err == nil:
		snap.license = &lic
		// Clamp a poisoned watermark (a past forward clock error) before it is
		// evaluated; Recover persists the clamped value.
		snap.watermark = boundedLicenseWatermark(0, lic.LastSeenAt, &lic, s.clockSkew())
	case errors.Is(err, gorm.ErrRecordNotFound):
	default:
		return nil, err
	}
	return snap, nil
}

// invalidate drops the cached snapshot so the next evaluation reloads from the
// database.
func (s *LicenseService) invalidate() {
	s.mu.Lock()
	s.snap = nil
	s.mu.Unlock()
}

// Recover rebuilds the license state from stored fields at startup: it raises
// the clock watermark, recomputes and persists the state snapshot and primes
// the cache. It never deletes a license.
func (s *LicenseService) Recover() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	snap, err := s.load()
	if err != nil {
		return err
	}
	now := s.now()
	if _, ok := normalizeLicenseProfile(snap.profile); !ok && Logger != nil {
		Logger.Warn("license activation profile is unknown; commercial features stay disabled until an administrator selects a valid profile", "profile", snap.profile)
	}
	if snap.license != nil {
		watermark := boundedLicenseWatermark(now.Unix(), snap.watermark, snap.license, s.clockSkew())
		if watermark < snap.license.LastSeenAt && Logger != nil {
			Logger.Warn("license clock watermark is beyond the plausible bound and was clamped", "seen", snap.license.LastSeenAt, "clamped", watermark)
		}
		state, _ := licenseState(snap.license, snap.profile, now.Unix(), watermark, s.clockSkew())
		updates := map[string]any{}
		if watermark != snap.license.LastSeenAt {
			updates["last_seen_at"] = watermark
		}
		if state != snap.license.State {
			updates["state"] = state
		}
		if len(updates) > 0 {
			if err := DB.Model(snap.license).Updates(updates).Error; err != nil {
				return err
			}
			snap.license.LastSeenAt = watermark
			snap.license.State = state
		}
		snap.watermark = watermark
	}
	s.mu.Lock()
	s.snap = snap
	s.mu.Unlock()
	s.logWarnings(s.Entitlements())
	return nil
}

// publicKeys resolves the configured verification keys. No default key exists.
func (s *LicenseService) publicKeys() ([]ed25519.PublicKey, error) {
	if Config == nil || len(Config.License.PublicKeyStrings()) == 0 {
		return nil, ErrLicenseNoPublicKey
	}
	keys, err := Config.License.ParsePublicKeys()
	if err != nil {
		return nil, ErrLicenseKeyConfig
	}
	return keys, nil
}

// Import verifies an offline artifact and applies it, replacing the current
// license (renewal is replacement). An invalid artifact never overwrites an
// applied license. Only payload-derived fields and the payload hash are stored.
func (s *LicenseService) Import(artifactText string) error {
	keys, err := s.publicKeys()
	if err != nil {
		return err
	}
	parsed, err := ParseLicenseArtifact([]byte(artifactText), keys)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	snap, err := s.load()
	if err != nil {
		return err
	}
	profile, ok := normalizeLicenseProfile(snap.profile)
	if !ok {
		return ErrLicenseProfileInvalid
	}
	if profile != model.LicenseProfileOff && parsed.Payload.Scope.Type != profile {
		return ErrLicenseScopeMismatch
	}
	now := s.now()

	quotas := make(map[string]uint64, len(parsed.Payload.Quotas))
	for name, value := range parsed.Payload.Quotas {
		if value == 0 {
			if Logger != nil {
				Logger.Warn("license quota is zero: treated as unset, not as a limit", "quota", name)
			}
			continue
		}
		quotas[name] = value
	}
	features := append([]string(nil), parsed.Payload.Features...)
	sort.Strings(features)
	featuresJSON, _ := json.Marshal(features)
	quotasJSON, _ := json.Marshal(quotas)

	row := model.License{
		LicenseId:       parsed.Payload.LicenseId,
		ScopeType:       parsed.Payload.Scope.Type,
		ScopeIdentifier: parsed.Payload.Scope.Identifier,
		Features:        string(featuresJSON),
		Quotas:          string(quotasJSON),
		IssuedAt:        parsed.Payload.IssuedAt,
		NotBefore:       parsed.Payload.NotBefore,
		ExpiresAt:       parsed.Payload.ExpiresAt,
		PolicyVersion:   parsed.Payload.PolicyVersion,
		Source:          model.LicenseSourceOfflineFile,
		ArtifactHash:    parsed.PayloadHash,
		ImportedAt:      now.Unix(),
		RevokedAt:       0,
	}
	// The watermark is monotonic but bounded: a forward clock error from an
	// earlier license must not lock the new one out beyond its own lifetime.
	watermark := boundedLicenseWatermark(now.Unix(), snap.watermark, &row, s.clockSkew())
	row.LastSeenAt = watermark
	row.State, _ = licenseState(&row, profile, now.Unix(), watermark, s.clockSkew())

	var existing model.License
	switch err := DB.Order("id asc").First(&existing).Error; {
	case errors.Is(err, gorm.ErrRecordNotFound):
		if err := DB.Create(&row).Error; err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		// Preserve the row (and its watermark) and replace its contents.
		// An explicit column map avoids overwriting unrelated metadata such
		// as created_at, which a full-row save would zero.
		updates := map[string]any{
			"license_id":       row.LicenseId,
			"scope_type":       row.ScopeType,
			"scope_identifier": row.ScopeIdentifier,
			"features":         row.Features,
			"quotas":           row.Quotas,
			"state":            row.State,
			"issued_at":        row.IssuedAt,
			"not_before":       row.NotBefore,
			"expires_at":       row.ExpiresAt,
			"policy_version":   row.PolicyVersion,
			"source":           row.Source,
			"artifact_hash":    row.ArtifactHash,
			"imported_at":      row.ImportedAt,
			"last_seen_at":     row.LastSeenAt,
			"revoked_at":       0,
		}
		if err := DB.Model(&existing).Updates(updates).Error; err != nil {
			return err
		}
	}
	s.invalidate()
	if Logger != nil {
		Logger.Info("license applied", "scope", row.ScopeType, "state", row.State, "expires", time.Unix(row.ExpiresAt, 0).UTC().Format(time.RFC3339))
	}
	s.logWarnings(s.Entitlements())
	return nil
}

// SetProfile changes the explicit activation profile. A change away from
// "off" requires confirmation because it starts commercial enforcement.
func (s *LicenseService) SetProfile(profile string, confirm bool) error {
	normalized, ok := normalizeLicenseProfile(profile)
	if !ok {
		return ErrLicenseProfileInvalid
	}
	if normalized != model.LicenseProfileOff && !confirm {
		return ErrLicenseProfileConfirm
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	// Any exit - success or failure - may have left the stored profile or
	// state different from the cached snapshot, so always drop it.
	defer s.invalidate()
	now := s.now()
	var activation model.LicenseActivation
	if err := DB.Order("id asc").First(&activation).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if activation.Id == 0 {
		activation = model.LicenseActivation{Profile: normalized}
		if err := DB.Create(&activation).Error; err != nil {
			return err
		}
	} else if activation.Profile != normalized {
		if err := DB.Model(&activation).Update("profile", normalized).Error; err != nil {
			return err
		}
	}

	// Keep the watermark and the state snapshot in sync with the new profile.
	var lic model.License
	switch err := DB.Order("id asc").First(&lic).Error; {
	case err == nil:
		watermark := boundedLicenseWatermark(now.Unix(), lic.LastSeenAt, &lic, s.clockSkew())
		state, _ := licenseState(&lic, normalized, now.Unix(), watermark, s.clockSkew())
		updates := map[string]any{}
		if watermark != lic.LastSeenAt {
			updates["last_seen_at"] = watermark
		}
		if state != lic.State {
			updates["state"] = state
		}
		if len(updates) > 0 {
			if err := DB.Model(&lic).Updates(updates).Error; err != nil {
				return err
			}
		}
	case errors.Is(err, gorm.ErrRecordNotFound):
	default:
		return err
	}
	s.logWarnings(s.Entitlements())
	return nil
}

// Revoke marks the applied license revoked. The row is kept (with the
// watermark) as evidence; importing a new artifact replaces it.
func (s *LicenseService) Revoke(confirm bool) error {
	if !confirm {
		return ErrLicenseRevokeConfirm
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var lic model.License
	if err := DB.Order("id asc").First(&lic).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrLicenseNotApplied
		}
		return err
	}
	if lic.RevokedAt == 0 {
		now := s.now().Unix()
		watermark := boundedLicenseWatermark(now, lic.LastSeenAt, &lic, s.clockSkew())
		if err := DB.Model(&lic).Updates(map[string]any{
			"revoked_at":   now,
			"state":        model.LicenseStateRevoked,
			"last_seen_at": watermark,
		}).Error; err != nil {
			return err
		}
	}
	s.invalidate()
	s.logWarnings(s.Entitlements())
	return nil
}

// ResetClock lowers the persisted watermark to the current (clamped) time so
// an administrator can recover from a forward clock error that left the
// installation in clock_rollback for a long time. It is an explicit,
// confirmed operation: it never deletes the license and never changes the
// signature-derived fields.
func (s *LicenseService) ResetClock(confirm bool) error {
	if !confirm {
		return ErrLicenseResetConfirm
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	defer s.invalidate()
	snap, err := s.load()
	if err != nil {
		return err
	}
	if snap.license == nil {
		return ErrLicenseNotApplied
	}
	now := s.now().Unix()
	// Clamped like every other watermark write: a clock that is still far in
	// the future cannot be reset into another multi-year lockout.
	watermark := boundedLicenseWatermark(now, 0, snap.license, s.clockSkew())
	state, _ := licenseState(snap.license, snap.profile, now, watermark, s.clockSkew())
	updates := map[string]any{"last_seen_at": watermark, "state": state}
	if err := DB.Model(snap.license).Updates(updates).Error; err != nil {
		return err
	}
	if Logger != nil {
		Logger.Warn("license clock watermark reset by administrator", "from", snap.license.LastSeenAt, "to", watermark)
	}
	s.logWarnings(s.Entitlements())
	return nil
}
