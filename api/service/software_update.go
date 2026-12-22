package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// SoftwareUpdateAsset is the public view of one approved output entry. Private
// entries keep their name and flag, but never their raw digest, raw size or raw
// download URL: their bytes carry secrets such as the client settings file.
// custom_.txt is the one derived exception: its public-transformed content is
// described and served instead of the stored private bytes.
type SoftwareUpdateAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	SHA256             string `json:"sha256"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Private            bool   `json:"private"`
}

// SoftwareUpdateTag is the public release description for one approved
// version. It is built only from active rows and exposes no database identity,
// store path or secret.
type SoftwareUpdateTag struct {
	TagName     string                `json:"tag_name"`
	Name        string                `json:"name"`
	PublishedAt int64                 `json:"published_at"`
	Assets      []SoftwareUpdateAsset `json:"assets"`
}

// SoftwareReleaseAssetHandle is one resolvable approved asset. Exactly one of
// Reader (local backend), SignedURL (remote backend) or Contents (a derived
// public asset such as the transformed custom_.txt) is set.
type SoftwareReleaseAssetHandle struct {
	Name      string
	Size      int64
	SHA256    string
	Reader    io.ReadCloser
	SignedURL string
	Contents  []byte
}

// LatestForChannel resolves the advertised release through ActiveFor, so a
// revoked or stale approval disappears on the very next call. With a platform
// it is exactly that row; without one the highest active version across the
// channel's platform rows is chosen for display.
func (s *SoftwareReleaseService) LatestForChannel(ctx context.Context, channel, platform string) (*model.SoftwareRelease, error) {
	if strings.TrimSpace(platform) != "" {
		return s.ActiveFor(ctx, channel, platform)
	}
	normalizedChannel, err := NormalizeSoftwareReleaseChannel(channel)
	if err != nil {
		return nil, err
	}
	var rows []model.SoftwareRelease
	if err := DB.Where("channel = ? AND state = ?", normalizedChannel, model.SoftwareReleaseStateActive).
		Order("platform ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	var best *model.SoftwareRelease
	for i := range rows {
		release, err := s.ActiveFor(ctx, normalizedChannel, rows[i].Platform)
		if err != nil {
			if IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorInvalid) {
				continue // explicit stale snapshot is not advertised
			}
			return nil, err
		}
		if best == nil {
			best = release
			continue
		}
		switch compare := compareSemver(release.Version, best.Version); {
		case compare > 0:
			best = release
		case compare == 0 && release.Platform < best.Platform:
			best = release
		}
	}
	if best == nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: errors.New("no active release for channel")}
	}
	return best, nil
}

// ReleaseForVersion returns every active row of the channel whose approval
// snapshot version equals the validated version. Each row is revalidated
// through ActiveFor; a row revoked or made stale in between is omitted.
func (s *SoftwareReleaseService) ReleaseForVersion(ctx context.Context, channel, version string) ([]*model.SoftwareRelease, error) {
	normalizedChannel, err := NormalizeSoftwareReleaseChannel(channel)
	if err != nil {
		return nil, err
	}
	version = strings.TrimSpace(version)
	if !utils.ValidateBuildVersion(version) {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("version is invalid")}
	}
	var rows []model.SoftwareRelease
	if err := DB.Where("channel = ? AND version = ? AND state = ?", normalizedChannel, version, model.SoftwareReleaseStateActive).
		Order("platform ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	active := make([]*model.SoftwareRelease, 0, len(rows))
	for i := range rows {
		release, err := s.ActiveFor(ctx, normalizedChannel, rows[i].Platform)
		if err != nil {
			if IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorInvalid) {
				continue // explicit stale snapshot is not advertised
			}
			return nil, err
		}
		active = append(active, release)
	}
	if len(active) == 0 {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: errors.New("no active release for version")}
	}
	return active, nil
}

// SoftwareUpdateTagFor builds the public tag view from active rows of one
// version. Private snapshot entries are listed without digest or URL.
func SoftwareUpdateTagFor(ctx context.Context, releases []*model.SoftwareRelease) (*SoftwareUpdateTag, error) {
	if len(releases) == 0 || releases[0] == nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: errors.New("no active release for version")}
	}
	view := &SoftwareUpdateTag{
		TagName:     releases[0].Version,
		Name:        releases[0].Version,
		PublishedAt: releases[0].ApprovedAt,
		Assets:      []SoftwareUpdateAsset{},
	}
	seen := make(map[string]struct{})
	for _, release := range releases {
		if release == nil {
			continue
		}
		if release.ApprovedAt > view.PublishedAt {
			view.PublishedAt = release.ApprovedAt
		}
		assets, err := model.DecodeSoftwareReleaseAssets(string(release.AssetsJSON))
		if err != nil {
			return nil, fmt.Errorf("decode release asset snapshot: %w", err)
		}
		for _, asset := range assets {
			identity := release.Platform + "/" + asset.Name
			if _, duplicate := seen[identity]; duplicate {
				continue
			}
			seen[identity] = struct{}{}
			public := SoftwareUpdateAsset{Name: asset.Name, Private: asset.Private}
			switch {
			case strings.EqualFold(asset.Name, "custom_.txt"):
				// The settings file always carries secrets, whatever the
				// snapshot flag claims. Describe only the transformed view.
				derived, err := publicCustomTxtAsset(ctx, release)
				if err != nil {
					if IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorUnavailable) {
						return nil, err
					}
					return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorConflict, Err: fmt.Errorf("release %d custom_.txt cannot be delivered publicly", release.Id)}
				}
				sum := sha256.Sum256(derived)
				public.Private = true
				public.Size = int64(len(derived))
				public.SHA256 = hex.EncodeToString(sum[:])
				public.BrowserDownloadURL = softwareUpdateDownloadURL(release.Channel, release.Platform, asset.Name)
			case !asset.Private:
				public.Size = asset.Size
				public.SHA256 = strings.ToLower(asset.SHA256)
				public.BrowserDownloadURL = softwareUpdateDownloadURL(release.Channel, release.Platform, asset.Name)
			default:
				// Never generalize the custom_.txt exception: every other
				// private entry stays unavailable, including its raw size.
			}
			view.Assets = append(view.Assets, public)
		}
	}
	sort.Slice(view.Assets, func(i, j int) bool {
		if view.Assets[i].Name != view.Assets[j].Name {
			return view.Assets[i].Name < view.Assets[j].Name
		}
		return view.Assets[i].BrowserDownloadURL < view.Assets[j].BrowserDownloadURL
	})
	return view, nil
}

// softwareUpdateDownloadURL is the public, permanent asset route. The route
// resolves the approval again, so it stays valid while the release does and
// never embeds a store location or a signed URL.
func softwareUpdateDownloadURL(channel, platform, name string) string {
	return "/api/software/download/" + url.PathEscape(channel) + "/" + url.PathEscape(platform) + "/" + url.PathEscape(name)
}

// validateSoftwareUpdateAssetName rejects anything that is not a flat snapshot
// name before any lookup. Traversal is reported as not-found so the response
// does not confirm what exists behind another path.
func validateSoftwareUpdateAssetName(name string) error {
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, '\x00') ||
		len(name) > maxPublishedOutputNameBytes {
		return &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: errors.New("release asset is not available")}
	}
	return nil
}

// OpenReleaseAsset resolves the active release for (channel, platform) and
// prepares exactly one approved asset. Private entries are never served. On a
// remote backend it returns a short-lived signed URL instead of opening bytes.
func (s *SoftwareReleaseService) OpenReleaseAsset(ctx context.Context, channel, platform, name string) (*SoftwareReleaseAssetHandle, error) {
	if err := validateSoftwareUpdateAssetName(name); err != nil {
		return nil, err
	}
	release, err := s.ActiveFor(ctx, channel, platform)
	if err != nil {
		return nil, err
	}
	assets, err := model.DecodeSoftwareReleaseAssets(string(release.AssetsJSON))
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("active release asset snapshot is unreadable")}
	}
	var asset model.SoftwareReleaseAsset
	found := false
	for _, candidate := range assets {
		if candidate.Name == name {
			asset, found = candidate, true
			break
		}
	}
	if !found {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: errors.New("release asset is not available")}
	}
	// custom_.txt is checked before the private flag: the file always carries
	// the client settings and secrets, whatever a stored snapshot claims, so it
	// is only ever served through the public transform.
	if strings.EqualFold(asset.Name, "custom_.txt") {
		contents, err := publicCustomTxtAsset(ctx, release)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(contents)
		return &SoftwareReleaseAssetHandle{
			Name:     asset.Name,
			Size:     int64(len(contents)),
			SHA256:   hex.EncodeToString(sum[:]),
			Contents: contents,
		}, nil
	}
	if asset.Private {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: errors.New("release asset is not available")}
	}
	store, err := ArtifactStoreFor()
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorUnavailable, Err: errors.New("artifact store is unavailable")}
	}
	key := artifactOutputPrefix(release.BuildId) + "/" + asset.Name
	handle := &SoftwareReleaseAssetHandle{Name: asset.Name, Size: asset.Size, SHA256: strings.ToLower(asset.SHA256)}
	if ArtifactStoreIsRemote() {
		ttl := global.Config.Storage.SignedURLTTL
		if ttl <= 0 {
			ttl = config.DefaultSignedURLTTL
		}
		presignCtx, cancel := context.WithTimeout(ctx, softwareReleaseMarkerTimeout)
		signed, err := store.SignedURL(presignCtx, key, ttl)
		cancel()
		if err != nil {
			return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorUnavailable, Err: errors.New("signed download URL is unavailable")}
		}
		handle.SignedURL = signed
		return handle, nil
	}
	reader, size, err := store.Open(ctx, key)
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorUnavailable, Err: errors.New("release asset is unavailable in the artifact store")}
	}
	if size >= 0 && size != asset.Size {
		_ = reader.Close()
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("stored asset size does not match the approved snapshot")}
	}
	handle.Reader = reader
	return handle, nil
}

// publicCustomTxtAsset reads the approved private custom_.txt from the store
// and returns its public-transformed base64(JSON) content. The raw bytes and
// digest are used only for the snapshot integrity check; neither is returned
// or logged.
func publicCustomTxtAsset(ctx context.Context, release *model.SoftwareRelease) ([]byte, error) {
	if release == nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("release is required")}
	}
	assets, err := model.DecodeSoftwareReleaseAssets(string(release.AssetsJSON))
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("active release asset snapshot is unreadable")}
	}
	var asset model.SoftwareReleaseAsset
	found := false
	for _, candidate := range assets {
		if strings.EqualFold(candidate.Name, "custom_.txt") {
			asset, found = candidate, true
			break
		}
	}
	if !found {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorNotFound, Err: errors.New("release asset is not available")}
	}
	store, err := ArtifactStoreFor()
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorUnavailable, Err: errors.New("artifact store is unavailable")}
	}
	readCtx, cancel := context.WithTimeout(ctx, softwareReleaseMarkerTimeout)
	defer cancel()
	reader, size, err := store.Open(readCtx, artifactOutputPrefix(release.BuildId)+"/"+asset.Name)
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorUnavailable, Err: errors.New("release asset is unavailable in the artifact store")}
	}
	defer func() { _ = reader.Close() }()
	if size >= 0 && size != asset.Size {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("stored asset size does not match the approved snapshot")}
	}
	limit := int64(base64.StdEncoding.EncodedLen(MaxPublicCustomTxtBytes))
	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorUnavailable, Err: errors.New("release asset is unreadable")}
	}
	if int64(len(raw)) > limit {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("approved custom_.txt exceeds public parsing bounds")}
	}
	sum := sha256.Sum256(raw)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), asset.SHA256) {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("stored asset does not match the approved snapshot")}
	}
	public, err := PublicCustomTxt(string(raw))
	if err != nil {
		return nil, &SoftwareReleaseError{Kind: SoftwareReleaseErrorInvalid, Err: errors.New("approved custom_.txt is not publicly deliverable")}
	}
	return []byte(public), nil
}
