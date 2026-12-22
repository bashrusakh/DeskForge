package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/artifactstore"
	"rustdesk-server/api/model"
)

// updatePrivateJSON is a valid native custom_.txt payload with one public
// setting and the fields an update cannot deliver.
const updatePrivateJSON = `{"conn-type":"outgoing","password":"password-secret","app-name":"rustqs","default-settings":{"allow-hide-cm":"Y","verification-method":"use-permanent-password","enable-audio":"Y","theme":"dark"}}`

func updatePrivateCustomTxt() string {
	return base64.StdEncoding.EncodeToString([]byte(updatePrivateJSON))
}

// privateCustomTxtWithPassword keeps the public settings identical and changes
// only the secret, so the redacted fingerprint is unchanged.
func privateCustomTxtWithPassword(password string) string {
	return base64.StdEncoding.EncodeToString([]byte(
		`{"conn-type":"outgoing","password":"` + password + `","app-name":"rustqs","default-settings":{"enable-audio":"Y"}}`,
	))
}

func digestString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// newSoftwareUpdateCandidate persists one completed build of platform with a
// canonical published output, so the public update resolvers can revalidate it.
func newSoftwareUpdateCandidate(t *testing.T, platform, version string) *model.CustomBuild {
	t.Helper()
	build := &model.CustomBuild{
		Status:           model.CustomBuildStatusBuilding,
		Platform:         platform,
		AppName:          "rustqs",
		Version:          version,
		GithubRunId:      701,
		GithubArtifactID: 801,
		CustomJson:       `{"enable_audio":true}`,
	}
	if _, err := (&CustomBuildService{}).CreateNormalized(build); err != nil {
		t.Fatalf("create %s candidate: %v", platform, err)
	}
	recordValidPublicationOutput(t, build, nil)
	if err := DB.Model(&model.CustomBuild{}).Where("id = ?", build.Id).Update("status", model.CustomBuildStatusDone).Error; err != nil {
		t.Fatalf("complete %s candidate: %v", platform, err)
	}
	if err := DB.First(build, build.Id).Error; err != nil {
		t.Fatalf("reload %s candidate: %v", platform, err)
	}
	return build
}

// TestSoftwareUpdateChannelCapability pins the opaque capability contract:
// empty approves allocate a fresh 32-character key, a deliberate key keeps its
// exact case, and a guessable operator name is rejected.
func TestSoftwareUpdateChannelCapability(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	svc := &SoftwareReleaseService{}

	first := approveRelease(t, newSoftwareReleaseCandidate(t, "", 0).Id, "", false)
	if len(first.Release.Channel) != softwareReleaseChannelLength ||
		!softwareReleaseChannelPattern.MatchString(first.Release.Channel) {
		t.Fatalf("generated channel = %q, want a %d-character capability", first.Release.Channel, softwareReleaseChannelLength)
	}
	if first.Release.UpdateUrl != "/api/software/releases/latest?channel="+first.Release.Channel+"&platform=windows" {
		t.Fatalf("update URL = %q, want the relative channel and platform URL", first.Release.UpdateUrl)
	}
	second := approveRelease(t, newSoftwareReleaseCandidate(t, "", 0).Id, "", false)
	if second.Release.Channel == first.Release.Channel {
		t.Fatalf("two generated approvals shared the channel %q", first.Release.Channel)
	}

	chosen := "AdminChosenKey_0123"
	third := approveRelease(t, newSoftwareReleaseCandidate(t, "", 0).Id, chosen, false)
	if third.Release.Channel != strings.ToLower(chosen) {
		t.Fatalf("chosen channel = %q, want canonical %q", third.Release.Channel, strings.ToLower(chosen))
	}
	if _, err := svc.Approve(newSoftwareReleaseCandidate(t, "", 0).Id, "stable", softwareReleaseOperator(), false); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorInvalid) {
		t.Fatalf("Approve(guessable name) error = %v, want typed invalid", err)
	}
}

// TestSoftwareUpdatePropagatesInternalErrors pins that only an explicit stale
// snapshot is skipped: a database error must not become an empty update answer
// or a partial tag.
func TestSoftwareUpdatePropagatesInternalErrors(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	svc := &SoftwareReleaseService{}
	channel := "CapabilityChannelInternal01"
	build := newSoftwareUpdateCandidate(t, "windows", "1.2.3")
	approveRelease(t, build.Id, channel, false)
	if err := DB.Migrator().DropTable(&model.CustomBuild{}); err != nil {
		t.Fatalf("drop build table: %v", err)
	}

	if _, err := svc.LatestForChannel(context.Background(), channel, ""); err == nil {
		t.Fatal("LatestForChannel masked a database error")
	} else if IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorNotFound) {
		t.Fatalf("LatestForChannel turned a database error into not-found: %v", err)
	}
	if _, err := svc.ReleaseForVersion(context.Background(), channel, "1.2.3"); err == nil {
		t.Fatal("ReleaseForVersion masked a database error")
	} else if IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorNotFound) {
		t.Fatalf("ReleaseForVersion turned a database error into not-found: %v", err)
	}
}

// TestSoftwareUpdateTagHidesOtherPrivateMetadata pins that the custom_.txt
// exception is not generalized: another private entry exposes neither size nor
// digest nor URL.
func TestSoftwareUpdateTagHidesOtherPrivateMetadata(t *testing.T) {
	assetsJSON, err := model.EncodeSoftwareReleaseAssets([]model.SoftwareReleaseAsset{{
		Name: "other.bin", Size: 123, SHA256: strings.Repeat("a", 64), Private: true,
	}})
	if err != nil {
		t.Fatalf("encode assets: %v", err)
	}
	view, err := SoftwareUpdateTagFor(context.Background(), []*model.SoftwareRelease{{
		Channel: "capabilitychannel01", Platform: "windows", Version: "1.2.3",
		AssetsJSON: model.SoftwareReleaseAssetsJSON(assetsJSON),
	}})
	if err != nil {
		t.Fatalf("SoftwareUpdateTagFor: %v", err)
	}
	if len(view.Assets) != 1 {
		t.Fatalf("tag assets = %#v, want one private entry", view.Assets)
	}
	asset := view.Assets[0]
	if asset.Name != "other.bin" || !asset.Private || asset.Size != 0 || asset.SHA256 != "" || asset.BrowserDownloadURL != "" {
		t.Fatalf("private asset = %#v, want name and flag only", asset)
	}
}

// TestSoftwareUpdateChannelIsCaseInsensitive pins the canonical lowercase
// identity shared by every engine, including MySQL's case-insensitive collation.
func TestSoftwareUpdateChannelIsCaseInsensitive(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	svc := &SoftwareReleaseService{}
	build := newSoftwareUpdateCandidate(t, "windows", "1.2.3")
	mixed := "CapabilityChannelCaseVariant01"
	approval := approveRelease(t, build.Id, mixed, false)
	canonical := strings.ToLower(mixed)
	if approval.Release.Channel != canonical {
		t.Fatalf("approved channel = %q, want %q", approval.Release.Channel, canonical)
	}
	var stored model.SoftwareRelease
	if err := DB.First(&stored, approval.Release.Id).Error; err != nil {
		t.Fatalf("read release: %v", err)
	}
	if stored.Channel != canonical {
		t.Fatalf("stored channel = %q, want %q", stored.Channel, canonical)
	}
	for _, variant := range []string{mixed, strings.ToUpper(mixed), canonical} {
		active, err := svc.ActiveFor(context.Background(), variant, "windows")
		if err != nil || active.Id != approval.Release.Id {
			t.Fatalf("ActiveFor(%q) = %#v, %v; want the one canonical release", variant, active, err)
		}
	}
}

// TestSoftwareUpdateLatestForChannel pins resolution through ActiveFor:
// per-channel isolation, platform selection, semver choice for display and
// immediate disappearance after revoke.
func TestSoftwareUpdateLatestForChannel(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	svc := &SoftwareReleaseService{}
	channel := "CapabilityChannel01"
	other := "CapabilityChannel02"

	windows := newSoftwareUpdateCandidate(t, "windows", "1.2.3")
	approveRelease(t, windows.Id, channel, false)
	latest, err := svc.LatestForChannel(context.Background(), channel, "")
	if err != nil || latest.Platform != "windows" || latest.Version != "1.2.3" {
		t.Fatalf("LatestForChannel(single) = %#v, %v", latest, err)
	}

	linux := newSoftwareUpdateCandidate(t, "linux", "1.5.0")
	approveRelease(t, linux.Id, channel, false)
	latest, err = svc.LatestForChannel(context.Background(), channel, "")
	if err != nil || latest.Platform != "linux" || latest.Version != "1.5.0" {
		t.Fatalf("LatestForChannel(display) = %#v, %v; want the highest version", latest, err)
	}
	latest, err = svc.LatestForChannel(context.Background(), channel, "windows")
	if err != nil || latest.Platform != "windows" || latest.Version != "1.2.3" {
		t.Fatalf("LatestForChannel(windows) = %#v, %v", latest, err)
	}

	isolated := newSoftwareUpdateCandidate(t, "windows", "9.0.0")
	approveRelease(t, isolated.Id, other, false)
	latest, err = svc.LatestForChannel(context.Background(), channel, "")
	if err != nil || latest.Version != "1.5.0" {
		t.Fatalf("LatestForChannel(channel) = %#v, %v; another channel leaked", latest, err)
	}

	if _, err := svc.Revoke(channel, "linux", softwareReleaseOperator(), "retired"); err != nil {
		t.Fatalf("Revoke(linux) error = %v", err)
	}
	latest, err = svc.LatestForChannel(context.Background(), channel, "")
	if err != nil || latest.Platform != "windows" {
		t.Fatalf("LatestForChannel after revoke = %#v, %v; want the remaining platform", latest, err)
	}
	if _, err := svc.Revoke(channel, "windows", softwareReleaseOperator(), "retired"); err != nil {
		t.Fatalf("Revoke(windows) error = %v", err)
	}
	if _, err := svc.LatestForChannel(context.Background(), channel, ""); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorNotFound) {
		t.Fatalf("LatestForChannel after revoking all = %v, want typed not-found", err)
	}
}

// TestSoftwareUpdateReleaseForVersionAndTag pins that the tag view is built
// from active rows of exactly one validated version and that private snapshot
// entries are listed without digest or download URL.
func TestSoftwareUpdateReleaseForVersionAndTag(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	svc := &SoftwareReleaseService{}
	channel := "CapabilityChannel03"

	windows := newSoftwareReleaseCandidateFull(t, "rustqs", "1.2.3", "", 0, updatePrivateCustomTxt())
	approveRelease(t, windows.Id, channel, false)
	linux := newSoftwareUpdateCandidate(t, "linux", "1.2.3")
	approveRelease(t, linux.Id, channel, false)

	releases, err := svc.ReleaseForVersion(context.Background(), channel, "1.2.3")
	if err != nil || len(releases) != 2 {
		t.Fatalf("ReleaseForVersion(1.2.3) = %d rows, %v; want 2", len(releases), err)
	}
	view, err := SoftwareUpdateTagFor(context.Background(), releases)
	if err != nil {
		t.Fatalf("SoftwareUpdateTagFor() error = %v", err)
	}
	if view.TagName != "1.2.3" || len(view.Assets) == 0 {
		t.Fatalf("tag view = %#v", view)
	}
	wantPublic, err := PublicCustomTxt(updatePrivateCustomTxt())
	if err != nil {
		t.Fatalf("public custom_.txt: %v", err)
	}
	privateSeen, publicSeen := false, false
	for _, asset := range view.Assets {
		switch {
		case asset.Private:
			privateSeen = true
			if asset.Name != "custom_.txt" {
				t.Fatalf("unexpected private asset: %#v", asset)
			}
			if asset.SHA256 != digestString(wantPublic) || asset.BrowserDownloadURL == "" ||
				asset.Size != int64(len(wantPublic)) {
				t.Fatalf("derived private asset = %#v, want the transformed metadata", asset)
			}
			if asset.SHA256 == digestString(updatePrivateCustomTxt()) || asset.Size == int64(len(updatePrivateCustomTxt())) {
				t.Fatalf("private asset exposed raw metadata: %#v", asset)
			}
		default:
			publicSeen = true
			if asset.SHA256 == "" || !strings.HasPrefix(asset.BrowserDownloadURL, "/api/software/download/") {
				t.Fatalf("public asset = %#v, want digest and download URL", asset)
			}
		}
	}
	if !privateSeen || !publicSeen {
		t.Fatalf("tag assets = %#v, want both a private and a public entry", view.Assets)
	}

	// Replacing the linux row with a newer version keeps the version index
	// exact: 1.2.3 now has only the windows row.
	linuxUpdate := newSoftwareUpdateCandidate(t, "linux", "2.0.0")
	approveRelease(t, linuxUpdate.Id, channel, true)
	releases, err = svc.ReleaseForVersion(context.Background(), channel, "1.2.3")
	if err != nil || len(releases) != 1 || releases[0].Platform != "windows" {
		t.Fatalf("ReleaseForVersion(1.2.3) after replacement = %#v, %v; want only windows", releases, err)
	}
	releases, err = svc.ReleaseForVersion(context.Background(), channel, "2.0.0")
	if err != nil || len(releases) != 1 || releases[0].Platform != "linux" {
		t.Fatalf("ReleaseForVersion(2.0.0) = %#v, %v; want the linux row", releases, err)
	}

	if _, err := svc.Revoke(channel, "windows", softwareReleaseOperator(), "retired"); err != nil {
		t.Fatalf("Revoke(windows) error = %v", err)
	}
	if _, err := svc.ReleaseForVersion(context.Background(), channel, "1.2.3"); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorNotFound) {
		t.Fatalf("ReleaseForVersion after revoke error = %v, want typed not-found", err)
	}
	if _, err := svc.ReleaseForVersion(context.Background(), channel, "not-a-version"); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorInvalid) {
		t.Fatalf("ReleaseForVersion(malformed) error = %v, want typed invalid", err)
	}
	if _, err := svc.ReleaseForVersion(context.Background(), channel, "9.9.9"); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorNotFound) {
		t.Fatalf("ReleaseForVersion(unknown) error = %v, want typed not-found", err)
	}
}

// fakeSignedStore keeps the local backend and adds presigning, so the remote
// branch can be exercised without network or credentials.
type fakeSignedStore struct {
	artifactstore.Store
	signed string
	err    error
	ttl    time.Duration
}

func (s *fakeSignedStore) SignedURL(_ context.Context, _ string, ttl time.Duration) (string, error) {
	s.ttl = ttl
	return s.signed, s.err
}

// TestSoftwareUpdateOpenReleaseAsset pins exact-byte local reads, private
// rejection, traversal rejection and the remote signed-URL branch.
func TestSoftwareUpdateOpenReleaseAsset(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	svc := &SoftwareReleaseService{}
	channel := "CapabilityChannel04"
	build := newSoftwareReleaseCandidateFull(t, "rustqs", "1.2.3", "", 0, updatePrivateCustomTxt())
	approveRelease(t, build.Id, channel, false)

	handle, err := svc.OpenReleaseAsset(context.Background(), channel, "windows", "rustqs.exe")
	if err != nil {
		t.Fatalf("OpenReleaseAsset(rustqs.exe) error = %v", err)
	}
	data, readErr := io.ReadAll(handle.Reader)
	closeErr := handle.Reader.Close()
	if readErr != nil || closeErr != nil || string(data) != "published" {
		t.Fatalf("asset bytes = %q, read=%v close=%v; want the stored output", data, readErr, closeErr)
	}

	for _, name := range []string{"missing.exe", "../rustqs.exe", "..", "state/1/published.json"} {
		if _, err := svc.OpenReleaseAsset(context.Background(), channel, "windows", name); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorNotFound) {
			t.Fatalf("OpenReleaseAsset(%q) error = %v, want typed not-found", name, err)
		}
	}

	wantPublic, err := PublicCustomTxt(updatePrivateCustomTxt())
	if err != nil {
		t.Fatalf("public custom_.txt: %v", err)
	}
	derived, err := svc.OpenReleaseAsset(context.Background(), channel, "windows", "custom_.txt")
	if err != nil {
		t.Fatalf("OpenReleaseAsset(custom_.txt) error = %v", err)
	}
	if derived.Contents == nil || derived.Reader != nil || derived.SignedURL != "" {
		t.Fatalf("derived custom_.txt handle = %#v, want transformed contents only", derived)
	}
	if string(derived.Contents) != wantPublic || derived.SHA256 != digestString(wantPublic) || derived.Size != int64(len(wantPublic)) {
		t.Fatalf("derived custom_.txt = %#v, want the transformed content metadata", derived)
	}
	if derived.SHA256 == digestString(updatePrivateCustomTxt()) {
		t.Fatal("derived custom_.txt exposed the raw private digest")
	}

	store, err := ArtifactStoreFor()
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}
	signed := "https://objects.example.test/bucket/output/1/rustqs.exe?X-Amz-Signature=short-lived"
	previousStore, previousRemote := ArtifactStoreFor, ArtifactStoreIsRemote
	previousSignedTTL := global.Config.Storage.SignedURLTTL
	global.Config.Storage.SignedURLTTL = 90 * time.Minute
	signedBackend := &fakeSignedStore{Store: store, signed: signed}
	ArtifactStoreFor = func() (artifactstore.Store, error) {
		return signedBackend, nil
	}
	ArtifactStoreIsRemote = func() bool { return true }
	t.Cleanup(func() {
		ArtifactStoreFor, ArtifactStoreIsRemote = previousStore, previousRemote
		global.Config.Storage.SignedURLTTL = previousSignedTTL
	})

	remote, err := svc.OpenReleaseAsset(context.Background(), channel, "windows", "rustqs.exe")
	if err != nil || remote.SignedURL != signed || remote.Reader != nil {
		t.Fatalf("OpenReleaseAsset(remote) = %#v, %v; want only the signed URL", remote, err)
	}
	if signedBackend.ttl != global.Config.Storage.SignedURLTTL {
		t.Fatalf("presign ttl = %v, want the configured %v", signedBackend.ttl, global.Config.Storage.SignedURLTTL)
	}
	remoteCustom, err := svc.OpenReleaseAsset(context.Background(), channel, "windows", "custom_.txt")
	if err != nil || remoteCustom.Contents == nil || remoteCustom.SignedURL != "" {
		t.Fatalf("OpenReleaseAsset(remote custom_.txt) = %#v, %v; want a proxy, not a signed URL", remoteCustom, err)
	}
	if string(remoteCustom.Contents) != wantPublic {
		t.Fatalf("remote custom_.txt contents = %q, want the transformed content", remoteCustom.Contents)
	}

	ArtifactStoreFor = func() (artifactstore.Store, error) {
		return &fakeSignedStore{Store: store, err: errors.New("presign failed for " + signed)}, nil
	}
	_, err = svc.OpenReleaseAsset(context.Background(), channel, "windows", "rustqs.exe")
	if err == nil {
		t.Fatal("OpenReleaseAsset(remote failure) returned no error")
	}
	if strings.Contains(err.Error(), signed) || strings.Contains(err.Error(), channel) {
		t.Fatalf("signed URL error leaked a secret or channel: %v", err)
	}
}

// TestSoftwareUpdateMalformedPrivateCustomTxtFailsClosed pins that content the
// public transform cannot parse is never served raw: the asset route reports
// invalid and the tag refuses to advertise it.
func TestSoftwareUpdateMalformedPrivateCustomTxtFailsClosed(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	svc := &SoftwareReleaseService{}
	channel := "CapabilityChannel05"
	build := newSoftwareReleaseCandidateFull(t, "rustqs", "1.2.3", "", 0, "not-json")
	// Approval now rejects this content, so seed the release row directly to
	// keep exercising the route/tag fail-closed defenses.
	source, err := OutputSourceForBuild(build)
	if err != nil {
		t.Fatalf("OutputSourceForBuild: %v", err)
	}
	files, err := source.Files(context.Background())
	if err != nil {
		t.Fatalf("source files: %v", err)
	}
	assets := make([]model.SoftwareReleaseAsset, 0, len(files))
	for _, file := range files {
		assets = append(assets, model.SoftwareReleaseAsset{
			Name: file.Name, Size: file.Size, SHA256: strings.ToLower(file.SHA256),
			Private: strings.EqualFold(file.Name, "custom_.txt"),
		})
	}
	assetsJSON, err := model.EncodeSoftwareReleaseAssets(assets)
	if err != nil {
		t.Fatalf("encode assets: %v", err)
	}
	fingerprint, err := SettingsFingerprint(build)
	if err != nil {
		t.Fatalf("settings fingerprint: %v", err)
	}
	if err := DB.Create(&model.SoftwareRelease{
		Channel: strings.ToLower(channel), Platform: "windows", AppName: build.AppName,
		PresetId: build.PresetId, SettingsFingerprint: fingerprint,
		BuildId: build.Id, Version: build.Version, PublishedDigest: build.PublishedDigest,
		AssetsJSON: model.SoftwareReleaseAssetsJSON(assetsJSON),
		State:      model.SoftwareReleaseStateActive, ApprovedAt: 1,
	}).Error; err != nil {
		t.Fatalf("seed malformed release: %v", err)
	}

	if _, err := svc.OpenReleaseAsset(context.Background(), channel, "windows", "custom_.txt"); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorInvalid) {
		t.Fatalf("OpenReleaseAsset(malformed) error = %v, want typed invalid", err)
	}
	releases, err := svc.ReleaseForVersion(context.Background(), channel, "1.2.3")
	if err != nil {
		t.Fatalf("ReleaseForVersion: %v", err)
	}
	if _, err := SoftwareUpdateTagFor(context.Background(), releases); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
		t.Fatalf("SoftwareUpdateTagFor(malformed) error = %v, want typed conflict", err)
	}
}
