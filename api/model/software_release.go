package model

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// SoftwareRelease states. A release row is the administrator's approval: only
// an active row may be advertised, and revoking it removes the version from the
// update surface immediately.
const (
	SoftwareReleaseStateActive  = "active"
	SoftwareReleaseStateRevoked = "revoked"
)

// SoftwareReleaseChannelIndex is the unique (channel, platform) identity: one
// approved version per update channel and platform.
const SoftwareReleaseChannelIndex = "idx_software_releases_channel_platform"

// Bounds for the approval-time asset snapshot. They mirror the publication
// marker's bounded file set without importing the service package.
const (
	MaxSoftwareReleaseAssetEntries = 4096
	MaxSoftwareReleaseAssetsBytes  = 4 << 20
)

// SoftwareReleaseAsset is one canonical published output entry snapshotted at
// approval. Private marks secret-bearing entries (such as custom_.txt) whose
// digest is stored for integrity but is not shown in administrative views.
type SoftwareReleaseAsset struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
	Private bool   `json:"private"`
}

// SoftwareReleaseAssetsJSON is the bounded asset snapshot column. MySQL TEXT
// holds only 64 KiB, below MaxSoftwareReleaseAssetsBytes, so it maps to
// LONGTEXT there and to TEXT elsewhere.
type SoftwareReleaseAssetsJSON string

// GormDBDataType selects a column type that can hold the accepted snapshot
// bound on each supported engine.
func (SoftwareReleaseAssetsJSON) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	if db != nil && db.Config != nil && db.Dialector != nil && db.Dialector.Name() == "mysql" {
		return "longtext"
	}
	return "text"
}

// SoftwareRelease is the administrator-approved client version advertised for
// one (channel, platform). The snapshot fields are immutable evidence of what
// was approved: the public update API revalidates them against the build and
// the committed publication marker before serving an update. It stores no
// custom_json, secret, download key or store path.
type SoftwareRelease struct {
	IdModel
	// Channel is the opaque capability key clients present to the update API,
	// stored in canonical lowercase form. Identity is case-insensitive:
	// validation lowercases input, matching MySQL's default collation.
	Channel  string `json:"channel" gorm:"size:64;not null;default:'';uniqueIndex:idx_software_releases_channel_platform,priority:1"`
	Platform string `json:"platform" gorm:"size:32;not null;default:'';uniqueIndex:idx_software_releases_channel_platform,priority:2"`
	// AppName and PresetId are the template identity. A channel may not switch
	// them (or the settings fingerprint) while its release is active.
	AppName  string `json:"app_name" gorm:"size:128;not null;default:''"`
	PresetId uint   `json:"preset_id" gorm:"not null;default:0"`
	// SettingsFingerprint is the SHA-256 of the redacted canonical settings
	// JSON, so it never depends on secret values.
	SettingsFingerprint string `json:"settings_fingerprint" gorm:"size:64;not null;default:''"`
	BuildId             uint   `json:"build_id" gorm:"not null;default:0;index"`
	Version             string `json:"version" gorm:"size:32;not null;default:''"`
	PublishedDigest     string `json:"published_digest" gorm:"size:64;not null;default:''"`
	// AssetsJSON is canonical JSON of the published output entries at approval.
	// It is storage-only; Safe exposes the decoded, redacted form.
	AssetsJSON       SoftwareReleaseAssetsJSON `json:"-"`
	State            string                    `json:"state" gorm:"size:16;not null;default:'active'"`
	ApprovedByUserId uint                      `json:"approved_by_user_id" gorm:"not null;default:0"`
	ApprovedAt       int64                     `json:"approved_at" gorm:"not null;default:0"`
	RevokedByUserId  uint                      `json:"revoked_by_user_id" gorm:"not null;default:0"`
	RevokedAt        int64                     `json:"revoked_at" gorm:"not null;default:0"`
	RevokeReason     string                    `json:"revoke_reason" gorm:"size:255;not null;default:''"`
	TimeModel
}

// SoftwareReleaseList is the paginated administrative list.
type SoftwareReleaseList struct {
	Releases []*SoftwareRelease `json:"list"`
	Pagination
}

// SoftwareReleaseSafe is the administrative response view. It never carries
// custom_json, secrets, download keys or store paths; private asset entries keep
// their name and size but not their digest. UpdateUrl carries the opaque channel
// capability, so this view is returned only to administrators.
type SoftwareReleaseSafe struct {
	Id                  uint                   `json:"id"`
	Channel             string                 `json:"channel"`
	UpdateUrl           string                 `json:"update_url"`
	Platform            string                 `json:"platform"`
	AppName             string                 `json:"app_name"`
	PresetId            uint                   `json:"preset_id"`
	SettingsFingerprint string                 `json:"settings_fingerprint"`
	BuildId             uint                   `json:"build_id"`
	Version             string                 `json:"version"`
	PublishedDigest     string                 `json:"published_digest"`
	Assets              []SoftwareReleaseAsset `json:"assets"`
	State               string                 `json:"state"`
	ApprovedByUserId    uint                   `json:"approved_by_user_id"`
	ApprovedAt          int64                  `json:"approved_at"`
	RevokedByUserId     uint                   `json:"revoked_by_user_id"`
	RevokedAt           int64                  `json:"revoked_at"`
	RevokeReason        string                 `json:"revoke_reason"`
	TimeModel
}

// SoftwareReleaseSafeList is the paginated administrative response view.
type SoftwareReleaseSafeList struct {
	Releases []*SoftwareReleaseSafe `json:"list"`
	Pagination
}

// Safe returns a response-only view. Private asset digests are omitted because
// they cover secret-bearing output that is never handed to an operator.
func (r *SoftwareRelease) Safe() (*SoftwareReleaseSafe, error) {
	if r == nil {
		return nil, nil
	}
	assets, err := DecodeSoftwareReleaseAssets(string(r.AssetsJSON))
	if err != nil {
		return nil, fmt.Errorf("decode release %d asset snapshot: %w", r.Id, err)
	}
	safeAssets := make([]SoftwareReleaseAsset, 0, len(assets))
	for _, asset := range assets {
		if asset.Private {
			asset.SHA256 = ""
		}
		safeAssets = append(safeAssets, asset)
	}
	return &SoftwareReleaseSafe{
		Id:      r.Id,
		Channel: r.Channel,
		UpdateUrl: "/api/software/releases/latest?channel=" + url.QueryEscape(r.Channel) +
			"&platform=" + url.QueryEscape(r.Platform),
		Platform:            r.Platform,
		AppName:             r.AppName,
		PresetId:            r.PresetId,
		SettingsFingerprint: r.SettingsFingerprint,
		BuildId:             r.BuildId,
		Version:             r.Version,
		PublishedDigest:     r.PublishedDigest,
		Assets:              safeAssets,
		State:               r.State,
		ApprovedByUserId:    r.ApprovedByUserId,
		ApprovedAt:          r.ApprovedAt,
		RevokedByUserId:     r.RevokedByUserId,
		RevokedAt:           r.RevokedAt,
		RevokeReason:        r.RevokeReason,
		TimeModel:           r.TimeModel,
	}, nil
}

// Safe returns the paginated response view.
func (l *SoftwareReleaseList) Safe() (*SoftwareReleaseSafeList, error) {
	if l == nil {
		return nil, nil
	}
	view := &SoftwareReleaseSafeList{Pagination: l.Pagination}
	if l.Releases != nil {
		view.Releases = make([]*SoftwareReleaseSafe, 0, len(l.Releases))
		for _, release := range l.Releases {
			safe, err := release.Safe()
			if err != nil {
				return nil, err
			}
			view.Releases = append(view.Releases, safe)
		}
	}
	return view, nil
}

// EncodeSoftwareReleaseAssets validates and canonicalizes an approval-time
// asset snapshot: unique flat names in sorted order, non-negative sizes,
// lowercase hex SHA-256 digests and the bounded encoded size.
func EncodeSoftwareReleaseAssets(assets []SoftwareReleaseAsset) (string, error) {
	if len(assets) > MaxSoftwareReleaseAssetEntries {
		return "", fmt.Errorf("release asset snapshot contains too many entries: %d", len(assets))
	}
	canonical := make([]SoftwareReleaseAsset, len(assets))
	copy(canonical, assets)
	sort.Slice(canonical, func(i, j int) bool { return canonical[i].Name < canonical[j].Name })
	for i, asset := range canonical {
		if asset.Name == "" || strings.ContainsAny(asset.Name, "/\\") || asset.Name == "." || asset.Name == ".." {
			return "", fmt.Errorf("release asset %d has an invalid name", i)
		}
		if i > 0 && canonical[i-1].Name == asset.Name {
			return "", fmt.Errorf("release asset snapshot contains duplicate %q", asset.Name)
		}
		if asset.Size < 0 {
			return "", fmt.Errorf("release asset %q has a negative size", asset.Name)
		}
		if !validSoftwareReleaseDigest(asset.SHA256) {
			return "", fmt.Errorf("release asset %q has an invalid digest", asset.Name)
		}
		canonical[i].SHA256 = strings.ToLower(asset.SHA256)
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode release asset snapshot: %w", err)
	}
	if len(encoded) > MaxSoftwareReleaseAssetsBytes {
		return "", fmt.Errorf("release asset snapshot exceeds %d bytes", MaxSoftwareReleaseAssetsBytes)
	}
	return string(encoded), nil
}

// DecodeSoftwareReleaseAssets strictly decodes a stored snapshot and re-runs
// the canonical encoder, so corrupt, reordered or over-bounded data is rejected
// instead of being presented as an approval record.
func DecodeSoftwareReleaseAssets(value string) ([]SoftwareReleaseAsset, error) {
	if value == "" {
		return []SoftwareReleaseAsset{}, nil
	}
	if len(value) > MaxSoftwareReleaseAssetsBytes {
		return nil, fmt.Errorf("release asset snapshot exceeds %d bytes", MaxSoftwareReleaseAssetsBytes)
	}
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	var assets []SoftwareReleaseAsset
	if err := decoder.Decode(&assets); err != nil {
		return nil, fmt.Errorf("decode release asset snapshot: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("release asset snapshot contains trailing data")
	}
	canonical, err := EncodeSoftwareReleaseAssets(assets)
	if err != nil {
		return nil, err
	}
	if canonical != value {
		return nil, fmt.Errorf("release asset snapshot is not canonical")
	}
	return assets, nil
}

func validSoftwareReleaseDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for _, char := range digest {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}
