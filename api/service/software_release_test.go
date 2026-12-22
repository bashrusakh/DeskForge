package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/lib/artifactstore"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// newSoftwareReleaseTestDB opens an isolated file-backed SQLite database with
// immediate write transactions so concurrent approve/revoke tests serialize
// like a real installation instead of failing with a deferred-lock upgrade.
func newSoftwareReleaseTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	t.Setenv(utils.SecretEncryptionKeyEnv, "software-release-test-key")
	dsn := filepath.Join(t.TempDir(), "software-release.db") + "?_txlock=immediate&_busy_timeout=5000&_journal_mode=WAL"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(2)
	if err := db.AutoMigrate(&model.CustomBuild{}, &model.SoftwareRelease{}); err != nil {
		t.Fatalf("migrate release models: %v", err)
	}
	previousDB, previousServices, previousOutputDir := DB, AllService, BuildOutputDir
	DB = db
	outputRoot := t.TempDir()
	BuildOutputDir = func(id uint) string {
		return filepath.Join(outputRoot, "output", strconv.FormatUint(uint64(id), 10))
	}
	AllService = &Service{
		CustomBuildService:     &CustomBuildService{},
		SoftwareReleaseService: &SoftwareReleaseService{},
	}
	t.Cleanup(func() {
		DB, AllService, BuildOutputDir = previousDB, previousServices, previousOutputDir
		_ = sqlDB.Close()
	})
	return db
}

func softwareReleaseOperator() *model.User {
	return &model.User{IdModel: model.IdModel{Id: 7}, Username: "operator"}
}

// newSoftwareReleaseCandidate persists one completed build whose canonical
// output is published with a private custom_.txt entry.
func newSoftwareReleaseCandidate(t *testing.T, customJSON string, presetID uint) *model.CustomBuild {
	return newSoftwareReleaseCandidateForApp(t, "rustqs", customJSON, presetID)
}

func newSoftwareReleaseCandidateForApp(t *testing.T, appName, customJSON string, presetID uint) *model.CustomBuild {
	return newSoftwareReleaseCandidateFull(t, appName, "1.2.3", customJSON, presetID, updatePrivateCustomTxt())
}

func newSoftwareReleaseCandidateVersion(t *testing.T, version, customJSON string, presetID uint) *model.CustomBuild {
	return newSoftwareReleaseCandidateFull(t, "rustqs", version, customJSON, presetID, updatePrivateCustomTxt())
}

func newSoftwareReleaseCandidateFull(t *testing.T, appName, version, customJSON string, presetID uint, privateContents string) *model.CustomBuild {
	t.Helper()
	if customJSON == "" {
		customJSON = `{"enable_audio":true}`
	}
	build := &model.CustomBuild{
		Status:           model.CustomBuildStatusBuilding,
		Platform:         "windows",
		AppName:          appName,
		Version:          version,
		PresetId:         presetID,
		GithubRunId:      501,
		GithubArtifactID: 601,
		CustomJson:       customJSON,
	}
	if _, err := (&CustomBuildService{}).CreateNormalized(build); err != nil {
		t.Fatalf("create candidate build: %v", err)
	}
	recordValidPublicationOutput(t, build, map[string]string{"custom_.txt": privateContents})
	if err := DB.Model(&model.CustomBuild{}).Where("id = ?", build.Id).Update("status", model.CustomBuildStatusDone).Error; err != nil {
		t.Fatalf("complete candidate build: %v", err)
	}
	if err := DB.First(build, build.Id).Error; err != nil {
		t.Fatalf("reload candidate build: %v", err)
	}
	return build
}

func approveRelease(t *testing.T, buildID uint, channel string, replace bool) *SoftwareReleaseApproval {
	t.Helper()
	approval, err := (&SoftwareReleaseService{}).Approve(buildID, channel, softwareReleaseOperator(), replace)
	if err != nil {
		t.Fatalf("Approve() error = %v", err)
	}
	return approval
}

// TestSoftwareReleaseApproveRequiresCompletedPublishedBuild pins that a
// successful build is not enough: the row must be done and its canonical
// output must be proven published.
func TestSoftwareReleaseApproveRequiresCompletedPublishedBuild(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	pending := &model.CustomBuild{
		Status: model.CustomBuildStatusPending, Platform: "windows", AppName: "rustqs", Version: "1.2.3",
		CustomJson: `{"enable_audio":true}`,
	}
	if _, err := (&CustomBuildService{}).CreateNormalized(pending); err != nil {
		t.Fatalf("create pending build: %v", err)
	}
	unpublished := &model.CustomBuild{
		Status: model.CustomBuildStatusDone, Platform: "windows", AppName: "rustqs", Version: "1.2.3",
		CustomJson: `{"enable_audio":true}`,
	}
	if _, err := (&CustomBuildService{}).CreateNormalized(unpublished); err != nil {
		t.Fatalf("create unpublished build: %v", err)
	}
	failed := newSoftwareReleaseCandidate(t, "", 0)
	if err := DB.Model(&model.CustomBuild{}).Where("id = ?", failed.Id).Update("status", model.CustomBuildStatusFailed).Error; err != nil {
		t.Fatalf("fail build: %v", err)
	}

	for _, tc := range []struct {
		name    string
		buildID uint
	}{
		{"pending", pending.Id},
		{"failed", failed.Id},
		{"unpublished", unpublished.Id},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&SoftwareReleaseService{}).Approve(tc.buildID, "channel-stable-0", softwareReleaseOperator(), false)
			if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
				t.Fatalf("Approve(%s) error = %v, want typed conflict", tc.name, err)
			}
		})
	}
}

// TestSoftwareReleaseApproveRejectsMismatchedCommittedMarker isolates the
// marker/digest agreement: the output itself is valid, but the committed store
// marker records a different digest than the build row.
func TestSoftwareReleaseApproveRejectsMismatchedCommittedMarker(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	store, err := ArtifactStoreFor()
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}
	marker, found, err := readPublishedOutputMarker(context.Background(), store, build)
	if err != nil || !found {
		t.Fatalf("read publication marker = %#v, found=%v, err=%v", marker, found, err)
	}
	marker.PublishedDigest = strings.Repeat("d", 64)
	encoded, err := json.Marshal(marker)
	if err != nil {
		t.Fatalf("encode marker: %v", err)
	}
	if _, err := store.Put(context.Background(), publishedOutputMarkerKey(build.Id), bytes.NewReader(encoded), int64(len(encoded))); err != nil {
		t.Fatalf("replace marker: %v", err)
	}
	if _, err := (&SoftwareReleaseService{}).Approve(build.Id, "channel-stable-0", softwareReleaseOperator(), false); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
		t.Fatalf("Approve() error = %v, want typed conflict for a mismatched marker", err)
	}
}

// TestSoftwareReleaseChannelRejectsTemplateSwitchUntilRevoke pins the channel
// identity: an active channel cannot silently switch preset, settings or app
// name, while a revoked channel may be re-approved with another template.
func TestSoftwareReleaseChannelRejectsTemplateSwitchUntilRevoke(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	base := newSoftwareReleaseCandidate(t, `{"enable_audio":true,"permanent_password":"template-secret-a"}`, 3)
	approveRelease(t, base.Id, "channel-stable-0", false)

	_, err := (&SoftwareReleaseService{}).Approve(base.Id, "channel-stable-0", softwareReleaseOperator(), false)
	if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
		t.Fatalf("approve without replace on an active channel error = %v, want typed conflict", err)
	}
	if approval := approveRelease(t, base.Id, "channel-stable-0", true); approval.Release.Id == 0 {
		t.Fatal("replace did not return the active release")
	}

	for _, tc := range []struct {
		name  string
		build *model.CustomBuild
	}{
		{"different settings", newSoftwareReleaseCandidate(t, `{"enable_audio":false}`, 3)},
		{"different preset", newSoftwareReleaseCandidate(t, `{"enable_audio":true}`, 4)},
		{"different app name", newSoftwareReleaseCandidateForApp(t, "other", `{"enable_audio":true}`, 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&SoftwareReleaseService{}).Approve(tc.build.Id, "channel-stable-0", softwareReleaseOperator(), true)
			if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
				t.Fatalf("Approve() error = %v, want typed conflict requiring revoke", err)
			}
		})
	}

	if _, err := (&SoftwareReleaseService{}).Revoke("channel-stable-0", "windows", softwareReleaseOperator(), "retire template"); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	switched := newSoftwareReleaseCandidate(t, `{"enable_audio":false,"permanent_password":"template-secret-b"}`, 4)
	approval := approveRelease(t, switched.Id, "channel-stable-0", false)
	if approval.Release.State != model.SoftwareReleaseStateActive || approval.Release.PresetId != 4 {
		t.Fatalf("re-approved release = %#v", approval.Release)
	}
	foundAudio := false
	for _, change := range approval.SettingsDiff {
		if change.Field == "enable_audio" {
			foundAudio = change.Old == "true" && change.New == "false"
		}
		if strings.Contains(change.Field, "password") {
			t.Fatalf("settings diff exposed a secret field: %#v", approval.SettingsDiff)
		}
	}
	if !foundAudio {
		t.Fatalf("settings diff = %#v, want enable_audio true->false", approval.SettingsDiff)
	}
	encoded, err := json.Marshal(approval)
	if err != nil {
		t.Fatalf("marshal approval: %v", err)
	}
	for _, secret := range []string{"template-secret-a", "template-secret-b"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("approval view exposed secret %q: %s", secret, encoded)
		}
	}
}

// TestSoftwareReleaseRevokeStopsActiveImmediately pins the authority rule:
// revoking the approval removes the version at once, keeps the snapshot, and a
// repeated revoke never reactivates or mutates it.
func TestSoftwareReleaseRevokeStopsActiveImmediately(t *testing.T) {
	db := newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	approveRelease(t, build.Id, "channel-stable-0", false)

	active, err := (&SoftwareReleaseService{}).ActiveFor(context.Background(), "channel-stable-0", "windows")
	if err != nil {
		t.Fatalf("ActiveFor() before revoke error = %v", err)
	}
	approvedDigest := active.PublishedDigest

	revoked, err := (&SoftwareReleaseService{}).Revoke("channel-stable-0", "windows", softwareReleaseOperator(), "superseded")
	if err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	if revoked.State != model.SoftwareReleaseStateRevoked || revoked.RevokeReason != "superseded" || revoked.PublishedDigest != approvedDigest {
		t.Fatalf("revoked release = %#v, want revoked state with the preserved snapshot", revoked)
	}
	if _, err := (&SoftwareReleaseService{}).ActiveFor(context.Background(), "channel-stable-0", "windows"); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorNotFound) {
		t.Fatalf("ActiveFor() after revoke error = %v, want typed not-found", err)
	}
	repeated, err := (&SoftwareReleaseService{}).Revoke("channel-stable-0", "windows", softwareReleaseOperator(), "again")
	if err != nil {
		t.Fatalf("second Revoke() error = %v, want the revoked view", err)
	}
	if repeated.State != model.SoftwareReleaseStateRevoked || repeated.RevokeReason != "superseded" {
		t.Fatalf("second Revoke() view = %#v, want the original revoked state", repeated)
	}
	var stored model.SoftwareRelease
	if err := db.Where("channel = ? AND platform = ?", "channel-stable-0", "windows").First(&stored).Error; err != nil {
		t.Fatalf("read release: %v", err)
	}
	if stored.State != model.SoftwareReleaseStateRevoked || stored.PublishedDigest != approvedDigest || stored.RevokeReason != "superseded" {
		t.Fatalf("stored release after repeated revoke = %#v", stored)
	}
}

// TestSoftwareReleaseActiveForFailsClosedOnStaleSnapshot covers each piece of
// the snapshot ActiveFor revalidates: build version, published digest,
// settings fingerprint and the committed store marker.
func TestSoftwareReleaseActiveForFailsClosedOnStaleSnapshot(t *testing.T) {
	db := newSoftwareReleaseTestDB(t)
	svc := &SoftwareReleaseService{}

	t.Run("version", func(t *testing.T) {
		build := newSoftwareReleaseCandidate(t, "", 0)
		approveRelease(t, build.Id, "channel-stale-v0", false)
		if err := db.Model(&model.CustomBuild{}).Where("id = ?", build.Id).Update("version", "9.9.9").Error; err != nil {
			t.Fatalf("mutate version: %v", err)
		}
		if _, err := svc.ActiveFor(context.Background(), "channel-stale-v0", "windows"); err == nil {
			t.Fatal("ActiveFor() accepted a changed build version")
		}
	})

	t.Run("published digest", func(t *testing.T) {
		build := newSoftwareReleaseCandidate(t, "", 0)
		approveRelease(t, build.Id, "channel-stale-d0", false)
		if err := db.Model(&model.CustomBuild{}).Where("id = ?", build.Id).Update("published_digest", strings.Repeat("b", 64)).Error; err != nil {
			t.Fatalf("mutate digest: %v", err)
		}
		if _, err := svc.ActiveFor(context.Background(), "channel-stale-d0", "windows"); err == nil {
			t.Fatal("ActiveFor() accepted a changed published digest")
		}
	})

	t.Run("settings fingerprint", func(t *testing.T) {
		build := newSoftwareReleaseCandidate(t, "", 0)
		approval := approveRelease(t, build.Id, "channel-stale-s0", false)
		if err := db.Model(&model.SoftwareRelease{}).Where("id = ?", approval.Release.Id).Update("settings_fingerprint", strings.Repeat("c", 64)).Error; err != nil {
			t.Fatalf("mutate fingerprint: %v", err)
		}
		if _, err := svc.ActiveFor(context.Background(), "channel-stale-s0", "windows"); err == nil {
			t.Fatal("ActiveFor() accepted a changed settings fingerprint")
		}
	})

	t.Run("committed marker", func(t *testing.T) {
		build := newSoftwareReleaseCandidate(t, "", 0)
		approveRelease(t, build.Id, "channel-stale-m0", false)
		store, err := ArtifactStoreFor()
		if err != nil {
			t.Fatalf("artifact store: %v", err)
		}
		if err := store.DeletePrefix(context.Background(), artifactStatePrefix(build.Id)); err != nil {
			t.Fatalf("delete publication marker: %v", err)
		}
		if _, err := svc.ActiveFor(context.Background(), "channel-stale-m0", "windows"); err == nil {
			t.Fatal("ActiveFor() accepted a missing committed marker")
		}
	})
}

// TestSoftwareReleaseAssetsSnapshotRedactsPrivateEntries pins the approval
// snapshot: public entries keep their digest, the private custom_.txt entry is
// recorded but its digest is not exposed in the safe view.
func TestSoftwareReleaseAssetsSnapshotRedactsPrivateEntries(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	approval := approveRelease(t, build.Id, "channel-stable-0", false)

	privateSeen, publicSeen := false, false
	for _, asset := range approval.Release.Assets {
		switch asset.Name {
		case "custom_.txt":
			privateSeen = asset.Private && asset.SHA256 == ""
		default:
			publicSeen = publicSeen || (!asset.Private && asset.SHA256 != "")
		}
	}
	if !privateSeen || !publicSeen {
		t.Fatalf("asset snapshot = %#v, want a redacted private entry and a public digest", approval.Release.Assets)
	}
	var stored model.SoftwareRelease
	if err := DB.First(&stored, approval.Release.Id).Error; err != nil {
		t.Fatalf("read stored release: %v", err)
	}
	assets, err := model.DecodeSoftwareReleaseAssets(string(stored.AssetsJSON))
	if err != nil {
		t.Fatalf("decode stored assets: %v", err)
	}
	for _, asset := range assets {
		if asset.Name == "custom_.txt" && (!asset.Private || asset.SHA256 == "") {
			t.Fatalf("stored private asset = %#v, want the recorded digest", asset)
		}
	}
}

// TestSoftwareReleaseApproveRevokeConcurrent pins the unique channel identity:
// racing an approval and a revocation leaves exactly one row whose state and
// ActiveFor result agree.
func TestSoftwareReleaseApproveRevokeConcurrent(t *testing.T) {
	db := newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	approveRelease(t, build.Id, "channel-race-000", false)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := (&SoftwareReleaseService{}).Approve(build.Id, "channel-race-000", softwareReleaseOperator(), true)
		errs <- err
	}()
	go func() {
		defer wg.Done()
		_, err := (&SoftwareReleaseService{}).Revoke("channel-race-000", "windows", softwareReleaseOperator(), "race")
		errs <- err
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorInvalid) && !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
			t.Fatalf("racing operation error = %v", err)
		}
	}

	var rows []model.SoftwareRelease
	if err := db.Where("channel = ? AND platform = ?", "channel-race-000", "windows").Find(&rows).Error; err != nil {
		t.Fatalf("read racing rows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("racing operations left %d rows, want 1", len(rows))
	}
	_, activeErr := (&SoftwareReleaseService{}).ActiveFor(context.Background(), "channel-race-000", "windows")
	switch rows[0].State {
	case model.SoftwareReleaseStateActive:
		if activeErr != nil {
			t.Fatalf("active row is not advertised: %v", activeErr)
		}
	case model.SoftwareReleaseStateRevoked:
		if activeErr == nil {
			t.Fatal("revoked row is still advertised")
		}
	default:
		t.Fatalf("unexpected racing state %q", rows[0].State)
	}
}

// TestSoftwareReleaseDeleteRevokesInSameTransaction pins that deleting an
// approved build removes its advertisement atomically: a rollback restores the
// active row, and the real delete leaves it revoked.
func TestSoftwareReleaseDeleteRevokesInSameTransaction(t *testing.T) {
	db := newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	approval := approveRelease(t, build.Id, "channel-stable-0", false)

	rollback := errors.New("simulated later failure")
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := revokeSoftwareReleasesForBuild(tx, build.Id); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("transaction error = %v, want the simulated failure", err)
	}
	var stored model.SoftwareRelease
	if err := db.First(&stored, approval.Release.Id).Error; err != nil {
		t.Fatalf("read release after rollback: %v", err)
	}
	if stored.State != model.SoftwareReleaseStateActive {
		t.Fatalf("release after rollback = %q, want active", stored.State)
	}

	if err := (&CustomBuildService{}).Delete(build); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	stored = model.SoftwareRelease{}
	if err := db.First(&stored, approval.Release.Id).Error; err != nil {
		t.Fatalf("read release after delete: %v", err)
	}
	if stored.State != model.SoftwareReleaseStateRevoked || stored.RevokeReason != "build deleted" {
		t.Fatalf("release after delete = %#v, want revoked for build deletion", stored)
	}
	if _, err := (&SoftwareReleaseService{}).ActiveFor(context.Background(), "channel-stable-0", "windows"); err == nil {
		t.Fatal("deleted build is still advertised")
	}
}

// TestSoftwareReleaseSettingsDiffMarksUndeliveredFields pins that a private
// settings change reports the fields an update cannot carry as metadata only.
func TestSoftwareReleaseSettingsDiffMarksUndeliveredFields(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	base := newSoftwareReleaseCandidateFull(t, "rustqs", "1.2.3",
		`{"enable_audio":true,"permanent_password":"secret-a"}`, 2, privateCustomTxtWithPassword("secret-a"))
	approveRelease(t, base.Id, "CapabilityChannelNotDelivered01", false)
	if _, err := (&SoftwareReleaseService{}).Revoke("CapabilityChannelNotDelivered01", "windows", softwareReleaseOperator(), "switch"); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	changed := newSoftwareReleaseCandidateFull(t, "rustqs", "1.2.4",
		`{"enable_audio":true,"permanent_password":"secret-b"}`, 2, privateCustomTxtWithPassword("secret-b"))
	approval := approveRelease(t, changed.Id, "CapabilityChannelNotDelivered01", false)

	seen := map[string]bool{"password": false, "allow-hide-cm": false, "verification-method": false}
	for _, change := range approval.SettingsDiff {
		if _, ok := seen[change.Field]; !ok {
			continue
		}
		seen[change.Field] = change.NotDelivered
		if change.Old != "" || change.New != "" {
			t.Fatalf("not-delivered field exposed values: %#v", change)
		}
	}
	for field, marked := range seen {
		if !marked {
			t.Fatalf("settings diff = %#v, want %q marked not_delivered", approval.SettingsDiff, field)
		}
	}
	encoded, err := json.Marshal(approval)
	if err != nil {
		t.Fatalf("marshal approval: %v", err)
	}
	if !strings.Contains(string(encoded), `"not_delivered":true`) {
		t.Fatalf("approval JSON = %s, want not_delivered metadata", encoded)
	}
	for _, secret := range []string{"secret-a", "secret-b"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("approval JSON leaked %q: %s", secret, encoded)
		}
	}
}

// TestSoftwareReleaseApprovalUpgradesLegacyLocalOutput pins the upgrade path:
// a build with only the database proof and a local output approves after the
// output is re-verified and its commit marker is written.
func TestSoftwareReleaseApprovalUpgradesLegacyLocalOutput(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	store, err := ArtifactStoreFor()
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}
	if err := store.DeletePrefix(context.Background(), artifactStatePrefix(build.Id)); err != nil {
		t.Fatalf("remove marker: %v", err)
	}
	if _, found, err := readPublishedOutputMarker(context.Background(), store, build); err != nil || found {
		t.Fatalf("marker before upgrade: found=%v err=%v", found, err)
	}

	approval := approveRelease(t, build.Id, "capabilitylegacy01", false)
	if approval.Release.Id == 0 {
		t.Fatal("approval returned no release")
	}
	marker, found, err := readPublishedOutputMarker(context.Background(), store, build)
	if err != nil || !found {
		t.Fatalf("marker after upgrade: found=%v err=%v", found, err)
	}
	if !publishedDigestMatches(marker.PublishedDigest, build.PublishedDigest) {
		t.Fatalf("marker digest = %q, want the stored digest %q", marker.PublishedDigest, build.PublishedDigest)
	}
}

// TestSoftwareReleaseApprovalRejectsCorruptLegacyLocalOutput pins that the
// upgrade path never writes a marker for bytes that do not match the stored
// publication proof.
func TestSoftwareReleaseApprovalRejectsCorruptLegacyLocalOutput(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	store, err := ArtifactStoreFor()
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}
	if err := store.DeletePrefix(context.Background(), artifactStatePrefix(build.Id)); err != nil {
		t.Fatalf("remove marker: %v", err)
	}
	entries, err := os.ReadDir(BuildOutputDir(build.Id))
	if err != nil {
		t.Fatalf("read local output: %v", err)
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), "custom_.txt") {
			continue
		}
		if err := os.WriteFile(filepath.Join(BuildOutputDir(build.Id), entry.Name()), []byte("corrupted"), 0600); err != nil {
			t.Fatalf("corrupt local output: %v", err)
		}
		break
	}

	_, err = (&SoftwareReleaseService{}).Approve(build.Id, "capabilitycorrupt01", softwareReleaseOperator(), false)
	if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
		t.Fatalf("Approve(corrupt legacy output) error = %v, want typed conflict", err)
	}
	if _, found, markerErr := readPublishedOutputMarker(context.Background(), store, build); markerErr != nil || found {
		t.Fatalf("corrupt output wrote a marker: found=%v err=%v", found, markerErr)
	}
}

// TestSoftwareReleaseApprovalRejectsUndeliverableCustomTxt pins that a private
// settings file the public transform cannot handle is rejected at approval.
func TestSoftwareReleaseApprovalRejectsUndeliverableCustomTxt(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidateFull(t, "rustqs", "1.2.3", "", 0, "not-base64")
	_, err := (&SoftwareReleaseService{}).Approve(build.Id, "capabilitycustom01", softwareReleaseOperator(), false)
	if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
		t.Fatalf("Approve(undeliverable custom_.txt) error = %v, want typed conflict", err)
	}
}

// TestSettingsFingerprintIsDeterministicAndSecretIndependent pins that the
// fingerprint covers canonical non-secret settings only.
func TestSettingsFingerprintIsDeterministicAndSecretIndependent(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	newBuild := func(customJSON string) *model.CustomBuild {
		build := &model.CustomBuild{
			Platform: "windows", AppName: "rustqs", Version: "1.2.3", CustomJson: customJSON,
		}
		if err := DB.Create(build).Error; err != nil {
			t.Fatalf("create build: %v", err)
		}
		return build
	}
	first := newBuild(`{"enable_audio":true,"permanent_password":"alpha-secret"}`)
	second := newBuild(`{"enable_audio":true,"permanent_password":"beta-secret"}`)
	third := newBuild(`{"enable_audio":false,"permanent_password":"alpha-secret"}`)

	firstFingerprint, err := SettingsFingerprint(first)
	if err != nil {
		t.Fatalf("SettingsFingerprint() error = %v", err)
	}
	repeated, err := SettingsFingerprint(first)
	if err != nil || repeated != firstFingerprint {
		t.Fatalf("SettingsFingerprint() is not deterministic: %q vs %q (%v)", firstFingerprint, repeated, err)
	}
	secondFingerprint, err := SettingsFingerprint(second)
	if err != nil {
		t.Fatalf("SettingsFingerprint(second) error = %v", err)
	}
	if secondFingerprint != firstFingerprint {
		t.Fatal("fingerprint depends on a secret value")
	}
	thirdFingerprint, err := SettingsFingerprint(third)
	if err != nil {
		t.Fatalf("SettingsFingerprint(third) error = %v", err)
	}
	if thirdFingerprint == firstFingerprint {
		t.Fatal("fingerprint ignores a non-secret setting")
	}
}

// TestSoftwareReleaseChannelValidation pins the opaque capability vocabulary:
// mixed-case tokens of 16-64 characters, preserved verbatim.
func TestSoftwareReleaseChannelValidation(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
		ok    bool
	}{
		{" CapabilityKey_0123 ", "capabilitykey_0123", true},
		{"abcDEF0123456789", "abcdef0123456789", true},
		{"", "", false},
		{"operator-name", "", false},
		{"short-key", "", false},
		{"bad channel key 0000", "", false},
		{"channel.with.dots00", "", false},
		{strings.Repeat("a", 65), "", false},
	} {
		got, err := NormalizeSoftwareReleaseChannel(tc.input)
		if tc.ok && (err != nil || got != tc.want) {
			t.Fatalf("NormalizeSoftwareReleaseChannel(%q) = %q, %v; want %q", tc.input, got, err, tc.want)
		}
		if !tc.ok && !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorInvalid) {
			t.Fatalf("NormalizeSoftwareReleaseChannel(%q) error = %v, want typed invalid", tc.input, err)
		}
	}
}

// TestSoftwareReleaseApproveClassifiesStoreFailureAsUnavailable pins that an
// operational artifact-store failure is 503-class, not a channel conflict.
func TestSoftwareReleaseApproveClassifiesStoreFailureAsUnavailable(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	previous := ArtifactStoreFor
	ArtifactStoreFor = func() (artifactstore.Store, error) { return nil, errors.New("store offline") }
	t.Cleanup(func() { ArtifactStoreFor = previous })

	_, err := (&SoftwareReleaseService{}).Approve(build.Id, "channel-store-00", softwareReleaseOperator(), false)
	if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorUnavailable) {
		t.Fatalf("Approve() error = %v, want typed unavailable", err)
	}
}

// TestSoftwareReleaseApproveRejectsBuildDeletedBeforeTransaction pins the
// approval/build-deletion ordering: the approval transaction locks the release
// row and then the build row, so a build deleted after the outer validation is
// rejected instead of leaving an active release for a missing build.
func TestSoftwareReleaseApproveRejectsBuildDeletedBeforeTransaction(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	previous := softwareReleaseBeforeApproveHook
	t.Cleanup(func() { softwareReleaseBeforeApproveHook = previous })
	var once sync.Once
	softwareReleaseBeforeApproveHook = func() {
		once.Do(func() {
			if err := (&CustomBuildService{}).Delete(build); err != nil {
				t.Fatalf("Delete() during approval = %v", err)
			}
		})
	}

	_, err := (&SoftwareReleaseService{}).Approve(build.Id, "channel-del-0000", softwareReleaseOperator(), false)
	if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
		t.Fatalf("Approve() error = %v, want typed conflict after deletion", err)
	}
	var count int64
	if err := DB.Model(&model.SoftwareRelease{}).Where("channel = ? AND platform = ?", "channel-del-0000", "windows").Count(&count).Error; err != nil {
		t.Fatalf("count releases: %v", err)
	}
	if count != 0 {
		t.Fatalf("approval created %d releases for a deleted build", count)
	}
}

// TestSoftwareReleaseApproveRejectsBuildMutatedBeforeTransaction pins that the
// locked build row is re-verified against the snapshot inputs: a settings
// mutation between validation and the transaction is a typed conflict.
func TestSoftwareReleaseApproveRejectsBuildMutatedBeforeTransaction(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, `{"enable_audio":true}`, 0)
	previous := softwareReleaseBeforeApproveHook
	t.Cleanup(func() { softwareReleaseBeforeApproveHook = previous })
	var once sync.Once
	softwareReleaseBeforeApproveHook = func() {
		once.Do(func() {
			updated := *build
			updated.CustomJson = `{"server_ip":"id.example:21116","key":"` + validRustDeskPublicKey +
				`","api_server":"https://api.example","relay_server":"relay.example:21117"}`
			if err := (&CustomBuildService{}).UpdateValidated(&updated); err != nil {
				t.Fatalf("UpdateValidated() during approval = %v", err)
			}
		})
	}

	_, err := (&SoftwareReleaseService{}).Approve(build.Id, "channel-mut-0000", softwareReleaseOperator(), false)
	if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
		t.Fatalf("Approve() error = %v, want typed conflict after mutation", err)
	}
	var count int64
	if err := DB.Model(&model.SoftwareRelease{}).Where("channel = ? AND platform = ?", "channel-mut-0000", "windows").Count(&count).Error; err != nil {
		t.Fatalf("count releases: %v", err)
	}
	if count != 0 {
		t.Fatalf("approval created %d releases for a mutated build", count)
	}
}

// TestSoftwareReleaseActiveForRejectsTamperedMarker pins that the committed
// marker file set still agrees with the approved asset snapshot.
func TestSoftwareReleaseActiveForRejectsTamperedMarker(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	approveRelease(t, build.Id, "channel-tamper-0", false)

	store, err := ArtifactStoreFor()
	if err != nil {
		t.Fatalf("artifact store: %v", err)
	}
	marker, found, err := readPublishedOutputMarker(context.Background(), store, build)
	if err != nil || !found {
		t.Fatalf("read marker = %#v, found=%v, err=%v", marker, found, err)
	}
	marker.Files[0].Size++
	encoded, err := json.Marshal(marker)
	if err != nil {
		t.Fatalf("encode tampered marker: %v", err)
	}
	if _, err := store.Put(context.Background(), publishedOutputMarkerKey(build.Id), bytes.NewReader(encoded), int64(len(encoded))); err != nil {
		t.Fatalf("write tampered marker: %v", err)
	}
	if _, err := (&SoftwareReleaseService{}).ActiveFor(context.Background(), "channel-tamper-0", "windows"); err == nil {
		t.Fatal("ActiveFor() accepted a marker that disagrees with the approved snapshot")
	}
}

// TestSoftwareReleaseSecretOnlyChangeIsTemplateChange pins that a changed
// private custom_.txt digest is a template change even though the redacted
// fingerprint is identical: the channel must be revoked before switching.
func TestSoftwareReleaseSecretOnlyChangeIsTemplateChange(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	base := newSoftwareReleaseCandidateFull(t, "rustqs", "1.2.3",
		`{"enable_audio":true,"permanent_password":"secret-a"}`, 2, privateCustomTxtWithPassword("secret-a"))
	approveRelease(t, base.Id, "channel-secret-0", false)
	changed := newSoftwareReleaseCandidateFull(t, "rustqs", "1.2.4",
		`{"enable_audio":true,"permanent_password":"secret-b"}`, 2, privateCustomTxtWithPassword("secret-b"))

	baseFingerprint, err := SettingsFingerprint(base)
	if err != nil {
		t.Fatalf("base fingerprint: %v", err)
	}
	changedFingerprint, err := SettingsFingerprint(changed)
	if err != nil {
		t.Fatalf("changed fingerprint: %v", err)
	}
	if baseFingerprint != changedFingerprint {
		t.Fatal("test setup: the redacted fingerprints must be identical")
	}

	if _, err := (&SoftwareReleaseService{}).Approve(changed.Id, "channel-secret-0", softwareReleaseOperator(), true); !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorConflict) {
		t.Fatalf("Approve(secret-only, replace) error = %v, want typed conflict", err)
	}
	if _, err := (&SoftwareReleaseService{}).Revoke("channel-secret-0", "windows", softwareReleaseOperator(), "switch template"); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	approval := approveRelease(t, changed.Id, "channel-secret-0", false)
	if approval.Release.BuildId != changed.Id {
		t.Fatalf("re-approved release = %#v, want the changed build", approval.Release)
	}
}

// TestSoftwareReleaseApproveUpdatesActiveVersion pins the positive replacement:
// a newer build of the same template supersedes the active release.
func TestSoftwareReleaseApproveUpdatesActiveVersion(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	first := newSoftwareReleaseCandidateVersion(t, "1.2.3", "", 0)
	approveRelease(t, first.Id, "channel-updates0", false)
	second := newSoftwareReleaseCandidateVersion(t, "2.0.0", "", 0)
	approval := approveRelease(t, second.Id, "channel-updates0", true)
	if approval.Release.Version != "2.0.0" || approval.Release.BuildId != second.Id {
		t.Fatalf("replacement release = %#v, want version 2.0.0", approval.Release)
	}
	active, err := (&SoftwareReleaseService{}).ActiveFor(context.Background(), "channel-updates0", "windows")
	if err != nil {
		t.Fatalf("ActiveFor() after replacement = %v", err)
	}
	if active.Version != "2.0.0" || active.BuildId != second.Id {
		t.Fatalf("active release = %#v, want version 2.0.0", active)
	}
}

// TestSoftwareReleaseListOrdersAndPages pins the administrative list order and
// pagination over the unique channel identity.
func TestSoftwareReleaseListOrdersAndPages(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	for _, channel := range []string{"channel-beta-000", "channel-alpha-00", "channel-stable-0"} {
		build := newSoftwareReleaseCandidate(t, "", 0)
		approveRelease(t, build.Id, channel, false)
	}
	first, err := (&SoftwareReleaseService{}).List(1, 2)
	if err != nil {
		t.Fatalf("List(1) error = %v", err)
	}
	if first.Total != 3 || len(first.Releases) != 2 ||
		first.Releases[0].Channel != "channel-alpha-00" || first.Releases[1].Channel != "channel-beta-000" {
		t.Fatalf("List(1) = %#v, want total 3 and alpha, beta", first)
	}
	second, err := (&SoftwareReleaseService{}).List(2, 2)
	if err != nil {
		t.Fatalf("List(2) error = %v", err)
	}
	if len(second.Releases) != 1 || second.Releases[0].Channel != "channel-stable-0" {
		t.Fatalf("List(2) = %#v, want stable", second)
	}
}

// ensure the approval view is JSON-safe: no secret ever reaches the response.
func TestSoftwareReleaseApprovalViewIsRedacted(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, `{"enable_audio":true,"permanent_password":"approval-secret"}`, 0)
	approval := approveRelease(t, build.Id, "channel-stable-0", false)
	encoded, err := json.Marshal(approval)
	if err != nil {
		t.Fatalf("marshal approval: %v", err)
	}
	for _, forbidden := range []string{"approval-secret", "permanent_password", "custom_json", "download_key"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("approval view contains %q: %s", forbidden, encoded)
		}
	}
	if !strings.Contains(string(encoded), fmt.Sprintf(`"build_id":%d`, build.Id)) {
		t.Fatalf("approval view lost the build identity: %s", encoded)
	}
}
