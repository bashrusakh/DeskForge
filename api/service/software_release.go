package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// SoftwareReleaseService owns the administrator approval lifecycle for client
// update releases. A version is advertised only while an administrator-approved
// row is active; it is never derived from a successful build alone.
type SoftwareReleaseService struct{}

// SoftwareReleaseError kinds. They are part of the admin API mapping contract,
// not user-facing prose.
const (
	SoftwareReleaseErrorInvalid     = "invalid"
	SoftwareReleaseErrorNotFound    = "not_found"
	SoftwareReleaseErrorConflict    = "conflict"
	SoftwareReleaseErrorUnavailable = "unavailable"
)

// softwareReleaseBeforeApproveHook runs between the outer build validation and
// the approval transaction. Tests use it to interleave a build mutation.
var softwareReleaseBeforeApproveHook = func() {}

// errSoftwareReleaseStoreUnavailable marks artifact-store failures during a
// release operation. They are operational unavailability, not a property of
// the requested channel state, so the controller maps them to 503.
var errSoftwareReleaseStoreUnavailable = errors.New("software release artifact store is unavailable")

// SoftwareReleaseError is the typed failure of a release operation. The cause
// stays available for logs and tests but callers must not echo it to clients.
type SoftwareReleaseError struct {
	Kind string
	Err  error
}

func (e *SoftwareReleaseError) Error() string {
	if e == nil || e.Err == nil {
		return "software release operation failed"
	}
	return e.Err.Error()
}

func (e *SoftwareReleaseError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsSoftwareReleaseErrorKind reports whether err is a typed release error of kind.
func IsSoftwareReleaseErrorKind(err error, kind string) bool {
	var releaseErr *SoftwareReleaseError
	return errors.As(err, &releaseErr) && releaseErr != nil && releaseErr.Kind == kind
}

// SoftwareReleaseSettingsChange is one non-secret settings field difference
// between the previously active release and the approved build. NotDelivered
// marks a field an update payload cannot carry, so a reinstall is required.
type SoftwareReleaseSettingsChange struct {
	Field        string `json:"field"`
	Old          string `json:"old"`
	New          string `json:"new"`
	NotDelivered bool   `json:"not_delivered"`
}

// SoftwareReleaseApproval is the result of an approval: the stored release view
// and the non-secret settings diff against the previous release row (the one it
// superseded, or the revoked row it re-approves).
type SoftwareReleaseApproval struct {
	Release      *model.SoftwareReleaseSafe      `json:"release"`
	SettingsDiff []SoftwareReleaseSettingsChange `json:"settings_diff"`
}

const (
	// maxSoftwareReleaseRevokeReasonBytes matches the stored column bound.
	maxSoftwareReleaseRevokeReasonBytes = 255
	// softwareReleaseChannelLength is the generated capability key length. It
	// sits inside the accepted 16-64 token range.
	softwareReleaseChannelLength = 32
	// softwareReleaseApproveAttempts bounds retries when two approvals race on
	// the unique (channel, platform) insert; the loser retries against the row
	// the winner committed.
	softwareReleaseApproveAttempts = 3
	// softwareReleaseMarkerTimeout bounds one marker read or presign call.
	softwareReleaseMarkerTimeout = 10 * time.Second
	// softwareReleaseApprovalTimeout bounds the artifact-store work of one
	// approval.
	softwareReleaseApprovalTimeout = 5 * time.Minute
)

// softwareReleaseChannelPattern is the canonical opaque capability
// vocabulary: a lowercase token long enough that an operator name or channel
// label cannot be guessed. It is deliberately not a human-readable channel
// name.
var softwareReleaseChannelPattern = regexp.MustCompile(`^[a-z0-9_-]{16,64}$`)

// softwareReleaseChannelAlphabet excludes characters that would need escaping
// in a query string or path segment. With 36 symbols over 32 characters a key
// carries about 165 bits, above the 150-bit floor.
const softwareReleaseChannelAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// NormalizeSoftwareReleaseChannel validates the opaque update-channel
// capability and canonicalizes it to lowercase. Channel identity is
// case-insensitive: MySQL's default collation compares case-insensitively, so
// storing one canonical form keeps every engine consistent.
func NormalizeSoftwareReleaseChannel(value string) (string, error) {
	channel := strings.ToLower(strings.TrimSpace(value))
	if !softwareReleaseChannelPattern.MatchString(channel) {
		return "", &SoftwareReleaseError{
			Kind: SoftwareReleaseErrorInvalid,
			Err:  errors.New("channel must be 16-64 characters of [A-Za-z0-9_-]"),
		}
	}
	return channel, nil
}

// newSoftwareReleaseChannel returns one cryptographically random capability
// key. crypto/rand.Int keeps every alphabet character equally likely.
func newSoftwareReleaseChannel() (string, error) {
	key := make([]byte, softwareReleaseChannelLength)
	alphabetSize := big.NewInt(int64(len(softwareReleaseChannelAlphabet)))
	for i := range key {
		index, err := rand.Int(rand.Reader, alphabetSize)
		if err != nil {
			return "", fmt.Errorf("generate update channel key: %w", err)
		}
		key[i] = softwareReleaseChannelAlphabet[index.Int64()]
	}
	return string(key), nil
}

// uniqueSoftwareReleaseChannel generates a key that no stored release uses.
// A collision is astronomically unlikely, but a duplicate would silently bind
// two unrelated templates, so it is checked rather than assumed.
func uniqueSoftwareReleaseChannel() (string, error) {
	for attempt := 0; attempt < softwareReleaseApproveAttempts; attempt++ {
		key, err := newSoftwareReleaseChannel()
		if err != nil {
			return "", err
		}
		var count int64
		if err := DB.Model(&model.SoftwareRelease{}).Where("channel = ?", key).Count(&count).Error; err != nil {
			return "", fmt.Errorf("check update channel key: %w", err)
		}
		if count == 0 {
			return key, nil
		}
	}
	return "", errors.New("could not allocate a unique update channel key")
}

func normalizeSoftwareReleasePlatform(value string) (string, error) {
	platform := strings.ToLower(strings.TrimSpace(value))
	if err := ValidateCustomPlatform(platform); err != nil {
		return "", &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: err}
	}
	return platform, nil
}

// SettingsFingerprint hashes the redacted canonical persisted settings, so two
// builds with identical non-secret configuration share a fingerprint regardless
// of secret values such as the permanent password.
func SettingsFingerprint(build *model.CustomBuild) (string, error) {
	if build == nil {
		return "", errors.New("build record is required")
	}
	settings, err := redactedSoftwareReleaseSettings(build)
	if err != nil {
		return "", err
	}
	canonical, err := json.Marshal(settings)
	if err != nil {
		return "", fmt.Errorf("encode redacted settings: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// redactedSoftwareReleaseSettings normalizes the stored build spec and keeps
// only the canonical non-secret settings. A non-empty payload that cannot be
// redacted fails closed instead of hashing an empty template.
func redactedSoftwareReleaseSettings(build *model.CustomBuild) (map[string]json.RawMessage, error) {
	normalized, err := NormalizeCustomBuildJSON(build.CustomJson, BuildRecordContext{
		Platform: build.Platform,
		AppName:  build.AppName,
		Version:  build.Version,
	})
	if err != nil {
		return nil, fmt.Errorf("normalize build settings: %w", err)
	}
	redacted := utils.RedactCustomBuilderJSON(normalized.PersistedJSON)
	if normalized.PersistedJSON != "" && redacted == "" {
		return nil, errors.New("redacted build settings are unavailable")
	}
	settings := map[string]json.RawMessage{}
	if redacted == "" {
		return settings, nil
	}
	if err := json.Unmarshal([]byte(redacted), &settings); err != nil {
		return nil, fmt.Errorf("decode redacted settings: %w", err)
	}
	return settings, nil
}

// List returns one page of releases ordered by channel and platform.
func (s *SoftwareReleaseService) List(page, pageSize uint) (*model.SoftwareReleaseList, error) {
	res := &model.SoftwareReleaseList{}
	tx := DB.Model(&model.SoftwareRelease{})
	if err := tx.Count(&res.Total).Error; err != nil {
		return nil, err
	}
	if err := tx.Order("channel ASC, platform ASC, id ASC").Scopes(Paginate(page, pageSize)).Find(&res.Releases).Error; err != nil {
		return nil, err
	}
	return res, nil
}

// Approve creates or supersedes the approved release for one (channel,
// platform). An empty channel allocates a fresh opaque capability key; a
// provided key must be a valid token the administrator deliberately chose
// (normally the one shown by the list). The build must be completed and its
// canonical published output must be fully readable on this administrative
// path; the approval snapshots the version, digest, asset list and settings
// fingerprint.
func (s *SoftwareReleaseService) Approve(buildID uint, channel string, operator *model.User, replace bool) (*SoftwareReleaseApproval, error) {
	channel = strings.TrimSpace(channel)
	if channel == "" {
		generated, err := uniqueSoftwareReleaseChannel()
		if err != nil {
			return nil, err
		}
		channel = generated
	}
	normalizedChannel, err := NormalizeSoftwareReleaseChannel(channel)
	if err != nil {
		return nil, err
	}
	if buildID == 0 {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("build_id is required")}
	}
	if operator == nil || operator.Id == 0 {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("operator is required")}
	}
	// Approval runs outside an HTTP context but its store work is still
	// bounded; the lifecycle operations themselves are short DB transactions.
	storeCtx, cancel := context.WithTimeout(context.Background(), softwareReleaseApprovalTimeout)
	defer cancel()

	var build model.CustomBuild
	if err := DB.First(&build, buildID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: fmt.Errorf("custom build %d does not exist", buildID)}
		}
		return nil, fmt.Errorf("load custom build %d: %w", buildID, err)
	}
	if build.Status != model.CustomBuildStatusDone {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("custom build %d is not completed", buildID)}
	}
	if _, _, err := ValidateCompletedPublishedOutput(&build); err != nil {
		kind := SoftwareReleaseErrorConflict
		// The completed-output check also reads the artifact store. Keep an
		// operational store failure at its distinct 503 classification
		// instead of turning it into a channel conflict.
		if errors.Is(err, errSoftwareReleaseStoreUnavailable) {
			kind = SoftwareReleaseErrorUnavailable
		} else if _, probeErr := requireCommittedSoftwareReleaseMarker(storeCtx, &build); errors.Is(probeErr, errSoftwareReleaseStoreUnavailable) {
			kind = SoftwareReleaseErrorUnavailable
		}
		return nil, &SoftwareReleaseError{Kind: kind, Err: fmt.Errorf("custom build %d is not a completed published output: %w", buildID, err)}
	}
	if err := ensureSoftwareReleaseCommittedMarker(storeCtx, &build); err != nil {
		kind := SoftwareReleaseErrorConflict
		if errors.Is(err, errSoftwareReleaseStoreUnavailable) {
			kind = SoftwareReleaseErrorUnavailable
		}
		return nil, &SoftwareReleaseError{Kind: kind, Err: fmt.Errorf("custom build %d committed publication: %w", buildID, err)}
	}
	fingerprint, err := SettingsFingerprint(&build)
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("custom build %d settings are not releasable: %w", buildID, err)}
	}
	assets, err := snapshotSoftwareReleaseAssets(storeCtx, &build)
	if err != nil {
		kind := SoftwareReleaseErrorConflict
		if errors.Is(err, errSoftwareReleaseStoreUnavailable) || IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorUnavailable) {
			kind = SoftwareReleaseErrorUnavailable
		}
		return nil, &SoftwareReleaseError{Kind: kind, Err: fmt.Errorf("custom build %d output assets are not releasable: %w", buildID, err)}
	}
	assetsJSON, err := model.EncodeSoftwareReleaseAssets(assets)
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: err}
	}

	now := time.Now().Unix()
	softwareReleaseBeforeApproveHook()
	var approval *SoftwareReleaseApproval
	for attempt := 0; attempt < softwareReleaseApproveAttempts; attempt++ {
		approval, err = approveSoftwareRelease(&build, normalizedChannel, operator, replace, fingerprint, assetsJSON, now)
		if err == nil {
			return approval, nil
		}
		if !isDuplicateKeyError(err) {
			return nil, err
		}
	}
	return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: errors.New("concurrent release approval did not converge")}
}

// approveSoftwareRelease runs the locked row state machine for one approval.
// The comparison, mutation and settings diff share one transaction so a
// concurrent approve/revoke cannot interleave between them.
func approveSoftwareRelease(build *model.CustomBuild, channel string, operator *model.User, replace bool, fingerprint, assetsJSON string, now int64) (*SoftwareReleaseApproval, error) {
	var approval *SoftwareReleaseApproval
	err := DB.Transaction(func(tx *gorm.DB) error {
		var previous model.SoftwareRelease
		lookup := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("channel = ? AND platform = ?", channel, build.Platform).
			First(&previous)
		if lookup.Error != nil && !errors.Is(lookup.Error, gorm.ErrRecordNotFound) {
			return lookup.Error
		}
		// Same lock order as CustomBuildService.Delete: release row first,
		// then the build row. The locked row is re-verified against the
		// snapshot inputs because the outer validation ran outside this
		// transaction.
		if err := verifySoftwareReleaseBuildSnapshot(tx, build, fingerprint); err != nil {
			return err
		}
		privateChanged := false
		if lookup.Error == nil {
			previousPrivate, err := softwareReleasePrivateAssetDigests(previous.AssetsJSON)
			if err != nil {
				return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("previous release asset snapshot is unreadable: %w", err)}
			}
			candidatePrivate, err := softwareReleasePrivateAssetDigests(model.SoftwareReleaseAssetsJSON(assetsJSON))
			if err != nil {
				return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: err}
			}
			privateChanged = !slices.Equal(previousPrivate, candidatePrivate)
		}
		settingsDiff := []SoftwareReleaseSettingsChange{}
		switch {
		case lookup.Error == nil:
			switch previous.State {
			case model.SoftwareReleaseStateActive:
				if previous.PresetId != build.PresetId || previous.AppName != build.AppName ||
					previous.SettingsFingerprint != fingerprint || privateChanged {
					return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: errors.New("channel is bound to a different client template; revoke the active release first")}
				}
				if !replace {
					return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: errors.New("channel already has an active release; approve with replace to supersede it")}
				}
			case model.SoftwareReleaseStateRevoked:
				// A revoked channel may be re-approved, including with another template.
			default:
				return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("release state %q is not supported", previous.State)}
			}
			diff, err := softwareReleaseSettingsDiff(tx, &previous, build)
			if err != nil {
				return err
			}
			settingsDiff = diff
			if privateChanged {
				settingsDiff = markUndeliveredSoftwareReleaseSettings(settingsDiff)
			}
			if err := tx.Model(&previous).Updates(map[string]any{
				"app_name":             build.AppName,
				"preset_id":            build.PresetId,
				"settings_fingerprint": fingerprint,
				"build_id":             build.Id,
				"version":              build.Version,
				"published_digest":     strings.ToLower(build.PublishedDigest),
				"assets_json":          assetsJSON,
				"state":                model.SoftwareReleaseStateActive,
				"approved_by_user_id":  operator.Id,
				"approved_at":          now,
				"revoked_by_user_id":   0,
				"revoked_at":           0,
				"revoke_reason":        "",
			}).Error; err != nil {
				return err
			}
			if err := tx.First(&previous, previous.Id).Error; err != nil {
				return err
			}
			view, err := previous.Safe()
			if err != nil {
				return err
			}
			approval = &SoftwareReleaseApproval{Release: view, SettingsDiff: settingsDiff}
		case errors.Is(lookup.Error, gorm.ErrRecordNotFound):
			row := &model.SoftwareRelease{
				Channel:             channel,
				Platform:            build.Platform,
				AppName:             build.AppName,
				PresetId:            build.PresetId,
				SettingsFingerprint: fingerprint,
				BuildId:             build.Id,
				Version:             build.Version,
				PublishedDigest:     strings.ToLower(build.PublishedDigest),
				AssetsJSON:          model.SoftwareReleaseAssetsJSON(assetsJSON),
				State:               model.SoftwareReleaseStateActive,
				ApprovedByUserId:    operator.Id,
				ApprovedAt:          now,
			}
			if err := tx.Create(row).Error; err != nil {
				return err
			}
			view, err := row.Safe()
			if err != nil {
				return err
			}
			approval = &SoftwareReleaseApproval{Release: view, SettingsDiff: settingsDiff}
		default:
			return lookup.Error
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return approval, nil
}

// verifySoftwareReleaseBuildSnapshot locks the build row and re-verifies it
// against the values validated outside the transaction.
func verifySoftwareReleaseBuildSnapshot(tx *gorm.DB, snapshot *model.CustomBuild, fingerprint string) error {
	if tx == nil || snapshot == nil {
		return errors.New("locked build verification requires a transaction and build record")
	}
	var locked model.CustomBuild
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, snapshot.Id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("custom build %d was deleted during approval", snapshot.Id)}
		}
		return err
	}
	if locked.Status != model.CustomBuildStatusDone ||
		locked.Platform != snapshot.Platform ||
		locked.AppName != snapshot.AppName ||
		locked.PresetId != snapshot.PresetId ||
		locked.Version != snapshot.Version ||
		!publishedDigestMatches(locked.PublishedDigest, snapshot.PublishedDigest) {
		return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("custom build %d changed during approval", snapshot.Id)}
	}
	lockedFingerprint, err := SettingsFingerprint(&locked)
	if err != nil {
		return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("custom build %d settings became unreadable: %w", snapshot.Id, err)}
	}
	if lockedFingerprint != fingerprint {
		return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("custom build %d settings changed during approval", snapshot.Id)}
	}
	return nil
}

// softwareReleasePrivateAssetDigests returns sorted name:digest pairs for the
// private snapshot entries. Their bytes carry secrets, so they are compared by
// digest and never by contents.
func softwareReleasePrivateAssetDigests(assetsJSON model.SoftwareReleaseAssetsJSON) ([]string, error) {
	assets, err := model.DecodeSoftwareReleaseAssets(string(assetsJSON))
	if err != nil {
		return nil, fmt.Errorf("decode release asset snapshot: %w", err)
	}
	digests := make([]string, 0, len(assets))
	for _, asset := range assets {
		if asset.Private {
			digests = append(digests, asset.Name+":"+strings.ToLower(asset.SHA256))
		}
	}
	sort.Strings(digests)
	return digests, nil
}

// softwareReleaseUndeliverableSettings are applied only by a full client
// install: the public custom_.txt transform removes them, so an update cannot
// carry their values.
var softwareReleaseUndeliverableSettings = []string{"password", "allow-hide-cm", "verification-method"}

// markUndeliveredSoftwareReleaseSettings flags the undeliverable fields without
// ever adding their values.
func markUndeliveredSoftwareReleaseSettings(diff []SoftwareReleaseSettingsChange) []SoftwareReleaseSettingsChange {
	marked := make(map[string]struct{}, len(diff))
	for i := range diff {
		for _, field := range softwareReleaseUndeliverableSettings {
			if diff[i].Field == field {
				diff[i].NotDelivered = true
				marked[field] = struct{}{}
			}
		}
	}
	for _, field := range softwareReleaseUndeliverableSettings {
		if _, ok := marked[field]; !ok {
			diff = append(diff, SoftwareReleaseSettingsChange{Field: field, NotDelivered: true})
		}
	}
	return diff
}

// softwareReleaseSettingsDiff compares the redacted settings of the previous
// release build with the candidate. A deleted previous build yields no diff;
// secret fields never enter either side because both are redacted.
func softwareReleaseSettingsDiff(tx *gorm.DB, previous *model.SoftwareRelease, current *model.CustomBuild) ([]SoftwareReleaseSettingsChange, error) {
	diff := []SoftwareReleaseSettingsChange{}
	var oldBuild model.CustomBuild
	if err := tx.First(&oldBuild, previous.BuildId).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return diff, nil
		}
		return nil, err
	}
	oldSettings, err := redactedSoftwareReleaseSettings(&oldBuild)
	if err != nil {
		return nil, err
	}
	newSettings, err := redactedSoftwareReleaseSettings(current)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(oldSettings)+len(newSettings))
	seen := make(map[string]struct{}, len(oldSettings)+len(newSettings))
	for name := range oldSettings {
		seen[name] = struct{}{}
		names = append(names, name)
	}
	for name := range newSettings {
		if _, ok := seen[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		oldValue, oldOK := oldSettings[name]
		newValue, newOK := newSettings[name]
		if oldOK == newOK && bytes.Equal(oldValue, newValue) {
			continue
		}
		diff = append(diff, SoftwareReleaseSettingsChange{Field: name, Old: string(oldValue), New: string(newValue)})
	}
	return diff, nil
}

// Revoke deactivates one release. The approval snapshot is preserved; the
// state change alone removes the version from ActiveFor. A missing release is
// not found, while repeating a revoke returns the stored revoked view so a
// lost response can be retried safely.
func (s *SoftwareReleaseService) Revoke(channel, platform string, operator *model.User, reason string) (*model.SoftwareReleaseSafe, error) {
	normalizedChannel, err := NormalizeSoftwareReleaseChannel(channel)
	if err != nil {
		return nil, err
	}
	normalizedPlatform, err := normalizeSoftwareReleasePlatform(platform)
	if err != nil {
		return nil, err
	}
	if operator == nil || operator.Id == 0 {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("operator is required")}
	}
	reason = strings.TrimSpace(reason)
	if len(reason) > maxSoftwareReleaseRevokeReasonBytes {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: fmt.Errorf("revoke reason exceeds %d bytes", maxSoftwareReleaseRevokeReasonBytes)}
	}

	var view *model.SoftwareReleaseSafe
	err = DB.Transaction(func(tx *gorm.DB) error {
		var release model.SoftwareRelease
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("channel = ? AND platform = ?", normalizedChannel, normalizedPlatform).
			First(&release).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: fmt.Errorf("no release for channel %q on %s", normalizedChannel, normalizedPlatform)}
			}
			return err
		}
		switch release.State {
		case model.SoftwareReleaseStateRevoked:
			// Idempotent repeat: the desired state already holds, so return
			// the stored view without mutating the snapshot.
			var err error
			view, err = release.Safe()
			return err
		case model.SoftwareReleaseStateActive:
		default:
			return &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("release state %q is not supported", release.State)}
		}
		if err := tx.Model(&release).Updates(map[string]any{
			"state":              model.SoftwareReleaseStateRevoked,
			"revoked_by_user_id": operator.Id,
			"revoked_at":         time.Now().Unix(),
			"revoke_reason":      reason,
		}).Error; err != nil {
			return err
		}
		if err := tx.First(&release, release.Id).Error; err != nil {
			return err
		}
		var err error
		view, err = release.Safe()
		return err
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// revokeSoftwareReleasesForBuild revokes active releases of buildID inside the
// caller's transaction. It is a no-op when the build was never approved, so
// ordinary build deletion keeps its existing behavior.
func revokeSoftwareReleasesForBuild(tx *gorm.DB, buildID uint) error {
	if tx == nil {
		return errors.New("transaction is required")
	}
	if buildID == 0 {
		return errors.New("build id is required")
	}
	var releases []model.SoftwareRelease
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("build_id = ? AND state = ?", buildID, model.SoftwareReleaseStateActive).
		Find(&releases).Error; err != nil {
		return err
	}
	if len(releases) == 0 {
		return nil
	}
	now := time.Now().Unix()
	for _, release := range releases {
		result := tx.Model(&model.SoftwareRelease{}).
			Where("id = ? AND state = ?", release.Id, model.SoftwareReleaseStateActive).
			Updates(map[string]any{
				"state":              model.SoftwareReleaseStateRevoked,
				"revoked_by_user_id": 0,
				"revoked_at":         now,
				"revoke_reason":      "build deleted",
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("release %d changed while revoking for build %d", release.Id, buildID)
		}
	}
	return nil
}

// ActiveFor resolves the currently advertised release for (channel, platform).
// It is the cheap public-API gate: it revalidates the approval snapshot against
// the build row and the committed publication marker but never hashes artifact
// bytes.
func (s *SoftwareReleaseService) ActiveFor(ctx context.Context, channel, platform string) (*model.SoftwareRelease, error) {
	normalizedChannel, err := NormalizeSoftwareReleaseChannel(channel)
	if err != nil {
		return nil, err
	}
	normalizedPlatform, err := normalizeSoftwareReleasePlatform(platform)
	if err != nil {
		return nil, err
	}
	var release model.SoftwareRelease
	if err := DB.Where("channel = ? AND platform = ?", normalizedChannel, normalizedPlatform).First(&release).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: fmt.Errorf("no release for channel %q on %s", normalizedChannel, normalizedPlatform)}
		}
		return nil, err
	}
	if release.State != model.SoftwareReleaseStateActive {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: fmt.Errorf("release for channel %q is %s", normalizedChannel, release.State)}
	}
	var build model.CustomBuild
	if err := DB.First(&build, release.BuildId).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("active release build is missing")}
		}
		return nil, err
	}
	if build.Status != model.CustomBuildStatusDone ||
		build.Platform != release.Platform ||
		build.AppName != release.AppName ||
		build.PresetId != release.PresetId ||
		build.Version != release.Version ||
		!publishedDigestMatches(build.PublishedDigest, release.PublishedDigest) {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("active release snapshot is stale")}
	}
	fingerprint, err := SettingsFingerprint(&build)
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: fmt.Errorf("active release settings are unreadable: %w", err)}
	}
	if fingerprint != release.SettingsFingerprint {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("active release settings changed")}
	}
	marker, err := requireCommittedSoftwareReleaseMarker(ctx, &build)
	if err != nil {
		kind := SoftwareReleaseErrorInvalid
		if errors.Is(err, errSoftwareReleaseStoreUnavailable) {
			kind = SoftwareReleaseErrorUnavailable
		}
		return nil, &SoftwareReleaseError{Kind: kind, Err: err}
	}
	assets, err := model.DecodeSoftwareReleaseAssets(string(release.AssetsJSON))
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: fmt.Errorf("active release asset snapshot is unreadable: %w", err)}
	}
	if err := softwareReleaseAssetsMatchMarker(marker.Files, assets); err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: err}
	}
	return &release, nil
}

// softwareReleaseAssetsMatchMarker compares the approved snapshot with the
// committed marker file set, including private entries by digest.
func softwareReleaseAssetsMatchMarker(markerFiles []OutputFile, assets []model.SoftwareReleaseAsset) error {
	if len(markerFiles) != len(assets) {
		return fmt.Errorf("active release snapshot has %d assets but the committed marker has %d", len(assets), len(markerFiles))
	}
	for index, asset := range assets {
		file := markerFiles[index]
		if file.Name != asset.Name || file.Size != asset.Size || !strings.EqualFold(file.SHA256, asset.SHA256) {
			return fmt.Errorf("active release asset %q does not match the committed publication", asset.Name)
		}
	}
	return nil
}

// requireCommittedSoftwareReleaseMarker proves the artifact store holds the
// commit marker for this build and that its digest is the row's published
// digest. It reads one small marker object and never streams output files.
func requireCommittedSoftwareReleaseMarker(ctx context.Context, build *model.CustomBuild) (*publishedOutputMarker, error) {
	if build == nil {
		return nil, errors.New("build record is required")
	}
	if build.PublicationRecordedAt <= 0 || !validPublishedDigest(build.PublishedDigest) {
		return nil, errors.New("publication marker or digest is missing")
	}
	store, err := ArtifactStoreFor()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	markerCtx, cancel := context.WithTimeout(ctx, softwareReleaseMarkerTimeout)
	defer cancel()
	marker, found, err := readPublishedOutputMarker(markerCtx, store, build)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	if !found {
		return nil, errors.New("committed publication marker is missing")
	}
	if !publishedDigestMatches(marker.PublishedDigest, build.PublishedDigest) {
		return nil, errors.New("committed publication marker does not match the published digest")
	}
	return marker, nil
}

// ensureSoftwareReleaseCommittedMarker requires a matching store marker, and
// upgrades a pre-existing build that has only the database proof plus its local
// output by re-verifying and publishing exactly that output first.
func ensureSoftwareReleaseCommittedMarker(ctx context.Context, build *model.CustomBuild) error {
	if build == nil {
		return errors.New("build record is required")
	}
	if build.PublicationRecordedAt <= 0 || !validPublishedDigest(build.PublishedDigest) {
		return errors.New("publication marker or digest is missing")
	}
	store, err := ArtifactStoreFor()
	if err != nil {
		return fmt.Errorf("%w: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	marker, found, err := readPublishedOutputMarker(ctx, store, build)
	if err != nil {
		return fmt.Errorf("%w: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	if found {
		if !publishedDigestMatches(marker.PublishedDigest, build.PublishedDigest) {
			return errors.New("committed publication marker does not match the published digest")
		}
		return nil
	}

	// Upgrade path: builds completed before the artifact store existed have a
	// database publication proof and a local output directory only. Verify it
	// exactly as publication does before writing the commit marker.
	outputDir := BuildOutputDir(build.Id)
	if _, statErr := os.Lstat(outputDir); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return errors.New("committed publication marker is missing and the local output is unavailable")
		}
		return fmt.Errorf("inspect local published output: %w", statErr)
	}
	if err := validateStoredProducerManifestOutput(build, outputDir); err != nil {
		return fmt.Errorf("local published output does not match the producer manifest: %w", err)
	}
	var outputFiles []OutputFile
	_, digest, err := publishedOutputManifestCapture(outputDir, build, &outputFiles)
	if err != nil {
		return fmt.Errorf("validate local published output: %w", err)
	}
	if !publishedDigestMatches(build.PublishedDigest, digest) {
		return errors.New("local published output digest does not match the stored published digest")
	}
	if err := publishPublishedOutput(ctx, build, digest, outputFiles, build.ProducerManifestJSON); err != nil {
		return fmt.Errorf("commit local published output: %w", err)
	}
	return nil
}

// snapshotSoftwareReleaseAssets records the canonical output file set at
// approval. Private entries come from the validated producer manifest and the
// known secret-bearing custom_.txt name.
func snapshotSoftwareReleaseAssets(ctx context.Context, build *model.CustomBuild) ([]model.SoftwareReleaseAsset, error) {
	source, err := OutputSourceForBuild(build)
	if err != nil {
		return nil, err
	}
	files, err := source.Files(ctx)
	if err != nil {
		return nil, err
	}
	private := map[string]struct{}{}
	if manifest, required, err := validateStoredProducerManifestIdentity(build); err != nil {
		return nil, err
	} else if required {
		for _, name := range manifest.PrivateFilenames {
			private[name] = struct{}{}
		}
	}
	assets := make([]model.SoftwareReleaseAsset, 0, len(files))
	seen := make(map[string]struct{}, len(files))
	for _, file := range files {
		if _, duplicate := seen[file.Name]; duplicate {
			return nil, fmt.Errorf("published output contains duplicate file %q", file.Name)
		}
		seen[file.Name] = struct{}{}
		if !validPublishedDigest(file.SHA256) {
			return nil, fmt.Errorf("published output file %q has no recorded digest", file.Name)
		}
		_, isPrivate := private[file.Name]
		if strings.EqualFold(file.Name, "custom_.txt") {
			if err := validateDeliverableCustomTxt(ctx, source, file); err != nil {
				return nil, err
			}
		}
		assets = append(assets, model.SoftwareReleaseAsset{
			Name:    file.Name,
			Size:    file.Size,
			SHA256:  strings.ToLower(file.SHA256),
			Private: isPrivate || strings.EqualFold(file.Name, "custom_.txt"),
		})
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].Name < assets[j].Name })
	return assets, nil
}

// validateDeliverableCustomTxt reads one private settings object through the
// canonical source and proves the public transform accepts it. The raw bytes
// are never returned or logged.
func validateDeliverableCustomTxt(ctx context.Context, source OutputSource, file OutputFile) error {
	if source == nil {
		return errors.New("published output source is required")
	}
	reader, size, err := source.Open(ctx, file.Name)
	if err != nil {
		return fmt.Errorf("open private custom_.txt: %w", err)
	}
	defer func() { _ = reader.Close() }()
	if size >= 0 && size != file.Size {
		return errors.New("private custom_.txt size does not match the approved snapshot")
	}
	limit := int64(base64.StdEncoding.EncodedLen(MaxPublicCustomTxtBytes))
	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return fmt.Errorf("read private custom_.txt: %w", err)
	}
	if int64(len(raw)) > limit {
		return errors.New("private custom_.txt exceeds public parsing bounds")
	}
	if _, err := PublicCustomTxt(string(raw)); err != nil {
		return fmt.Errorf("private custom_.txt cannot be delivered through the update channel: %w", err)
	}
	return nil
}
