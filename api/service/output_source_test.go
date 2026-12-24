package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/artifactstore"
	"rustdesk-server/api/model"

	"gorm.io/gorm"
)

func withTestArtifactStore(t *testing.T, root string, remote bool) artifactstore.Store {
	t.Helper()
	store, err := artifactstore.NewLocal(root)
	if err != nil {
		t.Fatalf("open test artifact store: %v", err)
	}
	previousStore := ArtifactStoreFor
	previousRemote := ArtifactStoreIsRemote
	ArtifactStoreFor = func() (artifactstore.Store, error) { return store, nil }
	ArtifactStoreIsRemote = func() bool { return remote }
	t.Cleanup(func() {
		ArtifactStoreFor = previousStore
		ArtifactStoreIsRemote = previousRemote
	})
	return store
}

func putTestStoreFile(t *testing.T, store artifactstore.Store, key, contents string) {
	t.Helper()
	if _, err := store.Put(context.Background(), key, strings.NewReader(contents), int64(len(contents))); err != nil {
		t.Fatalf("put %q: %v", key, err)
	}
}

func testOutputFile(name, contents string) OutputFile {
	digest := sha256.Sum256([]byte(contents))
	return OutputFile{Name: name, Size: int64(len(contents)), SHA256: hex.EncodeToString(digest[:])}
}

func putTestPublicationMarker(t *testing.T, store artifactstore.Store, build *model.CustomBuild, digest string, files []OutputFile) {
	t.Helper()
	marker := publishedOutputMarker{
		SchemaVersion:   publishedOutputMarkerSchemaVersion,
		BuildID:         build.Id,
		Version:         build.Version,
		PublishedDigest: digest,
		Files:           files,
	}
	encoded, err := json.Marshal(marker)
	if err != nil {
		t.Fatalf("encode test marker: %v", err)
	}
	if _, err := store.Put(context.Background(), publishedOutputMarkerKey(build.Id), bytes.NewReader(encoded), int64(len(encoded))); err != nil {
		t.Fatalf("put test marker: %v", err)
	}
}

func TestOutputSourcePrefersMarkerAndKeepsLegacyReadThrough(t *testing.T) {
	newCustomPersistenceDB(t)
	build := &model.CustomBuild{IdModel: model.IdModel{Id: 5}, Platform: "linux", AppName: "rustqs", Version: "1.2.3"}
	localDir := BuildOutputDir(build.Id)
	if err := os.MkdirAll(localDir, 0700); err != nil {
		t.Fatalf("create local output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "local.bin"), []byte("local"), 0600); err != nil {
		t.Fatalf("write local output: %v", err)
	}
	store := withTestArtifactStore(t, t.TempDir(), true)

	source, err := OutputSourceForBuild(build)
	if err != nil {
		t.Fatalf("OutputSourceForBuild() without marker error = %v", err)
	}
	files, err := source.Files(context.Background())
	if err != nil || len(files) != 1 || files[0].Name != "local.bin" {
		t.Fatalf("legacy source files = %#v, error = %v; want local.bin", files, err)
	}

	remote := testOutputFile("remote.bin", "remote")
	putTestStoreFile(t, store, artifactOutputPrefix(build.Id)+"/remote.bin", "remote")
	putTestPublicationMarker(t, store, build, strings.Repeat("a", 64), []OutputFile{remote})
	source, err = OutputSourceForBuild(build)
	if err != nil {
		t.Fatalf("OutputSourceForBuild() with marker error = %v", err)
	}
	files, err = source.Files(context.Background())
	if err != nil || len(files) != 1 || files[0].Name != "remote.bin" {
		t.Fatalf("marker source files = %#v, error = %v; want remote.bin", files, err)
	}
}

func TestOutputSourceRequiresMarkerWhenStoreHasObjects(t *testing.T) {
	newCustomPersistenceDB(t)
	build := &model.CustomBuild{IdModel: model.IdModel{Id: 6}, Platform: "linux", AppName: "rustqs", Version: "1.2.3"}
	store := withTestArtifactStore(t, t.TempDir(), true)
	putTestStoreFile(t, store, artifactOutputPrefix(build.Id)+"/rustqs.bin", "orphan")

	if _, err := OutputSourceForBuild(build); !errors.Is(err, ErrPublishedOutputUnavailable) {
		t.Fatalf("OutputSourceForBuild() error = %v, want unavailable without a marker", err)
	}
}

func TestOutputSourceDoesNotFallBackOnStoreError(t *testing.T) {
	newCustomPersistenceDB(t)
	build := &model.CustomBuild{IdModel: model.IdModel{Id: 7}, Platform: "linux", AppName: "rustqs", Version: "1.2.3"}
	localDir := BuildOutputDir(build.Id)
	if err := os.MkdirAll(localDir, 0700); err != nil {
		t.Fatalf("create local output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "local.bin"), []byte("local"), 0600); err != nil {
		t.Fatalf("write local output: %v", err)
	}
	base := withTestArtifactStore(t, t.TempDir(), true)
	injected := errors.New("simulated artifact store outage")
	ArtifactStoreFor = func() (artifactstore.Store, error) {
		return markerErrorStore{Store: base, buildID: build.Id, err: injected}, nil
	}

	if _, err := OutputSourceForBuild(build); !errors.Is(err, injected) {
		t.Fatalf("OutputSourceForBuild() error = %v, want the store error without local fallback", err)
	}
}

type markerErrorStore struct {
	artifactstore.Store
	buildID uint
	err     error
}

func (s markerErrorStore) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if key == publishedOutputMarkerKey(s.buildID) {
		return nil, 0, s.err
	}
	return s.Store.Open(ctx, key)
}

func TestOutputSourceDigestMatchesDirectoryValidation(t *testing.T) {
	newCustomPersistenceDB(t)
	build := &model.CustomBuild{IdModel: model.IdModel{Id: 8}, Platform: "linux", AppName: "rustqs", Version: "1.2.3"}
	localDir := BuildOutputDir(build.Id)
	if err := os.MkdirAll(localDir, 0700); err != nil {
		t.Fatalf("create local output: %v", err)
	}
	for name, contents := range map[string]string{"b.bin": "second", "a.bin": "first"} {
		if err := os.WriteFile(filepath.Join(localDir, name), []byte(contents), 0600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	enumerated, err := enumerateOutputFiles(localDir, build)
	if err != nil {
		t.Fatalf("enumerate local output: %v", err)
	}
	_, localDigest, files, err := publishedOutputDigest(context.Background(), build, enumerated, func(_ context.Context, name string) (io.ReadCloser, int64, error) {
		return openLocalOutputFile(localDir, name)
	})
	if err != nil {
		t.Fatalf("directory validation error = %v", err)
	}

	store := withTestArtifactStore(t, t.TempDir(), true)
	for _, file := range files {
		contents, err := os.ReadFile(filepath.Join(localDir, file.Name))
		if err != nil {
			t.Fatalf("read local %s: %v", file.Name, err)
		}
		putTestStoreFile(t, store, artifactOutputPrefix(build.Id)+"/"+file.Name, string(contents))
	}
	putTestPublicationMarker(t, store, build, localDigest, files)
	source, err := OutputSourceForBuild(build)
	if err != nil {
		t.Fatalf("OutputSourceForBuild() error = %v", err)
	}
	_, sourceDigest, _, err := publishedOutputDigestFromSource(context.Background(), build, source)
	if err != nil {
		t.Fatalf("source digest error = %v", err)
	}
	if sourceDigest != localDigest {
		t.Fatalf("source digest = %q, want directory digest %q", sourceDigest, localDigest)
	}

	putTestStoreFile(t, store, artifactOutputPrefix(build.Id)+"/a.bin", "FIRST")
	if _, _, _, err := publishedOutputDigestFromSource(context.Background(), build, source); err == nil {
		t.Fatal("source digest accepted tampered content")
	}
}

// recordingArtifactStore records Put order and can fail one write.
type recordingArtifactStore struct {
	artifactstore.Store
	mu     sync.Mutex
	puts   []string
	failOn string
	failed bool
	onPut  func(string)
}

func (s *recordingArtifactStore) Put(ctx context.Context, key string, r io.Reader, size int64) (string, error) {
	s.mu.Lock()
	if s.failOn != "" && !s.failed && strings.Contains(key, s.failOn) {
		s.failed = true
		s.mu.Unlock()
		return "", errors.New("simulated artifact store write failure")
	}
	s.puts = append(s.puts, key)
	s.mu.Unlock()
	if s.onPut != nil {
		s.onPut(key)
	}
	return s.Store.Put(ctx, key, r, size)
}

func (s *recordingArtifactStore) recordedPuts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.puts...)
}

func newPublicationBuild(t *testing.T) (*model.CustomBuild, *gorm.DB) {
	t.Helper()
	db := newCustomPersistenceDB(t)
	build := &model.CustomBuild{
		Status:              model.CustomBuildStatusExtracting,
		Platform:            "windows",
		Version:             "1.2.3",
		AppName:             "rustqs",
		BuildRef:            strings.Repeat("a", 40),
		SourceTag:           "1.2.3",
		AssetsRelease:       "offline-assets-1.2.3",
		AssetsReleaseID:     12,
		GithubRunId:         17,
		GithubProvider:      "github",
		GithubRepo:          "owner/repo",
		GithubWorkflow:      "workflow.yml",
		WorkflowSelector:    legacyWorkflowExecutionRef,
		GithubRef:           strings.Repeat("a", 40),
		GithubArtifactName:  "artifact",
		GithubArtifactID:    42,
		GithubRunUrl:        "https://api.github.com/repos/owner/repo/actions/runs/17",
		GithubHtmlUrl:       "https://github.com/owner/repo/actions/runs/17",
		AssetsReleaseAssets: string(mustTestReleaseAssetsJSON(t)),
	}
	if err := db.Create(build).Error; err != nil {
		t.Fatalf("create publication build: %v", err)
	}
	outDir := BuildOutputDir(build.Id)
	if err := os.MkdirAll(outDir, 0700); err != nil {
		t.Fatalf("create publication output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "rustqs.exe"), []byte("published"), 0600); err != nil {
		t.Fatalf("write publication output: %v", err)
	}
	return build, db
}

func TestRecordPublishedOutputCommitsStoreBeforeDatabaseMarker(t *testing.T) {
	build, db := newPublicationBuild(t)
	store := &recordingArtifactStore{Store: withTestArtifactStore(t, t.TempDir(), true)}
	ArtifactStoreFor = func() (artifactstore.Store, error) { return store, nil }
	markerKey := publishedOutputMarkerKey(build.Id)
	store.onPut = func(key string) {
		if key != markerKey {
			return
		}
		var row model.CustomBuild
		if err := db.Select("publication_recorded_at", "published_digest").First(&row, build.Id).Error; err != nil {
			t.Fatalf("read row while writing the store marker: %v", err)
		}
		if row.PublicationRecordedAt != 0 || row.PublishedDigest != "" {
			t.Fatalf("database marker written before the store marker: %#v", row)
		}
	}
	manifest := producerManifestForBuild(build, map[string]string{"rustqs.exe": "published"})

	if err := (&CustomBuildService{}).RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err != nil {
		t.Fatalf("RecordPublishedOutput() error = %v", err)
	}
	var stored model.CustomBuild
	if err := db.First(&stored, build.Id).Error; err != nil {
		t.Fatalf("read published build: %v", err)
	}
	if stored.PublicationRecordedAt <= 0 || !validPublishedDigest(stored.PublishedDigest) {
		t.Fatalf("publication proof not stored: %#v", stored)
	}
	puts := store.recordedPuts()
	if len(puts) == 0 || puts[len(puts)-1] != markerKey {
		t.Fatalf("marker was not the last store write: %v", puts)
	}
	sawStaging, sawOutput := false, false
	for _, key := range puts[:len(puts)-1] {
		if strings.HasSuffix(key, "/published.json") {
			t.Fatalf("marker written before the file uploads: %v", puts)
		}
		if strings.HasPrefix(key, artifactStagingPrefix(build.Id)+"/") && strings.HasSuffix(key, "/rustqs.exe") {
			sawStaging = true
		}
		if key == artifactOutputPrefix(build.Id)+"/rustqs.exe" {
			sawOutput = true
		}
	}
	if !sawStaging || !sawOutput {
		t.Fatalf("canonical file was not uploaded and promoted before the marker: %v", puts)
	}
	if _, _, err := store.Open(context.Background(), artifactOutputPrefix(build.Id)+"/rustqs.exe"); err != nil {
		t.Fatalf("canonical output missing from store: %v", err)
	}
}

func TestRecordPublishedOutputLeavesNoMarkerWhenUploadFails(t *testing.T) {
	build, db := newPublicationBuild(t)
	store := &recordingArtifactStore{Store: withTestArtifactStore(t, t.TempDir(), true), failOn: "staging/"}
	ArtifactStoreFor = func() (artifactstore.Store, error) { return store, nil }
	manifest := producerManifestForBuild(build, map[string]string{"rustqs.exe": "published"})

	if err := (&CustomBuildService{}).RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err == nil {
		t.Fatal("RecordPublishedOutput() error = nil for failed upload")
	}
	var stored model.CustomBuild
	if err := db.First(&stored, build.Id).Error; err != nil {
		t.Fatalf("read unpublished build: %v", err)
	}
	if stored.PublicationRecordedAt != 0 || stored.PublishedDigest != "" {
		t.Fatalf("failed upload stored publication proof: %#v", stored)
	}
	if _, _, err := store.Open(context.Background(), publishedOutputMarkerKey(build.Id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("publication marker after failed upload = %v, want absent", err)
	}
	if _, err := os.Stat(BuildOutputDir(build.Id)); err != nil {
		t.Fatalf("failed publication removed the recoverable local output: %v", err)
	}
	for _, prefix := range []string{artifactOutputPrefix(build.Id), artifactStagingPrefix(build.Id)} {
		objects, err := store.List(context.Background(), prefix)
		if err != nil {
			t.Fatalf("list %q after failed upload: %v", prefix, err)
		}
		if len(objects) != 0 {
			t.Fatalf("failed upload left objects under %q: %#v", prefix, objects)
		}
	}
}

func TestRecordPublishedOutputRejectsMismatchedMarker(t *testing.T) {
	build, db := newPublicationBuild(t)
	store := withTestArtifactStore(t, t.TempDir(), true)
	putTestPublicationMarker(t, store, build, strings.Repeat("b", 64), []OutputFile{testOutputFile("rustqs.exe", "published")})
	manifest := producerManifestForBuild(build, map[string]string{"rustqs.exe": "published"})

	if err := (&CustomBuildService{}).RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err == nil {
		t.Fatal("RecordPublishedOutput() error = nil for mismatched store marker")
	}
	var stored model.CustomBuild
	if err := db.First(&stored, build.Id).Error; err != nil {
		t.Fatalf("read unpublished build: %v", err)
	}
	if stored.PublicationRecordedAt != 0 || stored.PublishedDigest != "" {
		t.Fatalf("mismatched marker stored publication proof: %#v", stored)
	}
	existing, found, err := readPublishedOutputMarker(context.Background(), store, build)
	if err != nil || !found {
		t.Fatalf("read seeded marker: found=%v error=%v", found, err)
	}
	if existing.PublishedDigest != strings.Repeat("b", 64) {
		t.Fatalf("seeded marker was overwritten: %#v", existing)
	}
}

func TestCustomBuildDeleteRemovesArtifactStorePrefixes(t *testing.T) {
	db := newCustomPersistenceDB(t)
	build := &model.CustomBuild{Status: model.CustomBuildStatusDone}
	if err := db.Create(build).Error; err != nil {
		t.Fatalf("create build: %v", err)
	}
	store := withTestArtifactStore(t, t.TempDir(), true)
	putTestStoreFile(t, store, artifactOutputPrefix(build.Id)+"/artifact.bin", "output")
	putTestStoreFile(t, store, publishedOutputMarkerKey(build.Id), "{}")
	putTestStoreFile(t, store, artifactStagingPrefix(build.Id)+"/1/artifact.bin", "staging")

	if err := (&CustomBuildService{}).Delete(build); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	for _, prefix := range []string{artifactOutputPrefix(build.Id), artifactStatePrefix(build.Id), artifactStagingPrefix(build.Id)} {
		objects, err := store.List(context.Background(), prefix)
		if err != nil {
			t.Fatalf("list %q after delete: %v", prefix, err)
		}
		if len(objects) != 0 {
			t.Fatalf("objects remain under %q: %#v", prefix, objects)
		}
	}
}

func TestSweepBuildOutputTombstoneRetriesArtifactStoreCleanup(t *testing.T) {
	newCustomPersistenceDB(t)
	outputRoot := t.TempDir()
	const buildID = uint(321)
	if _, err := ensureBuildOutputDeletionTombstone(outputRoot, buildID); err != nil {
		t.Fatalf("create tombstone: %v", err)
	}
	tombstone := buildOutputDeletionTombstonePath(outputRoot, buildID)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(tombstone, old, old); err != nil {
		t.Fatalf("age tombstone: %v", err)
	}

	base := withTestArtifactStore(t, t.TempDir(), true)
	putTestStoreFile(t, base, artifactOutputPrefix(buildID)+"/artifact.bin", "output")
	putTestStoreFile(t, base, publishedOutputMarkerKey(buildID), "{}")
	putTestStoreFile(t, base, artifactStagingPrefix(buildID)+"/1/artifact.bin", "staging")
	failing := &failOnceDeleteStore{Store: base}
	ArtifactStoreFor = func() (artifactstore.Store, error) { return failing, nil }

	now := time.Now()
	if err := SweepBuildOutputTemps(outputRoot, now, time.Hour, nil); err == nil {
		t.Fatal("SweepBuildOutputTemps() error = nil, want the store cleanup failure")
	}
	if _, err := os.Stat(tombstone); err != nil {
		t.Fatalf("tombstone removed after failed store cleanup: %v", err)
	}
	prefixes := []string{artifactOutputPrefix(buildID), artifactStatePrefix(buildID), artifactStagingPrefix(buildID)}
	for _, prefix := range prefixes {
		objects, err := base.List(context.Background(), prefix)
		if err != nil {
			t.Fatalf("list %q: %v", prefix, err)
		}
		if len(objects) == 0 {
			t.Fatalf("store prefix %q was already cleaned after the failed sweep", prefix)
		}
	}

	if err := SweepBuildOutputTemps(outputRoot, now, time.Hour, nil); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if _, err := os.Stat(tombstone); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tombstone after retry = %v, want removed", err)
	}
	for _, prefix := range prefixes {
		objects, err := base.List(context.Background(), prefix)
		if err != nil {
			t.Fatalf("list %q after retry: %v", prefix, err)
		}
		if len(objects) != 0 {
			t.Fatalf("objects remain under %q after retry: %#v", prefix, objects)
		}
	}
}

type failOnceDeleteStore struct {
	artifactstore.Store
	mu     sync.Mutex
	failed bool
}

func (s *failOnceDeleteStore) DeletePrefix(ctx context.Context, prefix string) error {
	s.mu.Lock()
	if !s.failed {
		s.failed = true
		s.mu.Unlock()
		return errors.New("simulated artifact store delete failure")
	}
	s.mu.Unlock()
	return s.Store.DeletePrefix(ctx, prefix)
}

func TestOutputSourceDigestGolden(t *testing.T) {
	cases := []struct {
		name   string
		build  *model.CustomBuild
		files  map[string]string
		digest string
	}{
		{
			name: "windows",
			build: &model.CustomBuild{
				IdModel:             model.IdModel{Id: 1234},
				Platform:            "windows",
				AppName:             "rustqs",
				Version:             "1.2.3",
				GithubRunId:         5678,
				GithubArtifactID:    9012,
				GithubProvider:      "github",
				GithubRepo:          "owner/repo",
				GithubWorkflow:      "workflow.yml",
				WorkflowSelector:    "rustqs/workflows",
				GithubRef:           "refs/heads/main",
				GithubArtifactName:  "client-artifact",
				GithubRunUrl:        "https://api.github.com/repos/owner/repo/actions/runs/5678",
				GithubHtmlUrl:       "https://github.com/owner/repo/actions/runs/5678",
				GithubSourceSha:     "0123456789abcdef0123456789abcdef01234567",
				BuildRef:            "89abcdef0123456789abcdef0123456789abcdef",
				SourceTag:           "v1.2.3",
				AssetsRelease:       "offline-assets-1.2.3",
				AssetsReleaseID:     12,
				AssetsReleaseAssets: `[{"id":101,"name":"windows-x64-release.zip","digest":"sha256:1111"}]`,
			},
			files:  map[string]string{"helper.dll": "helper-bytes", "rustqs.exe": "windows-binary"},
			digest: "2815d815494b6ef43bd01575c1eae8637ff3452848ecde90e547c98142b1307e",
		},
		{
			name: "linux",
			build: &model.CustomBuild{
				IdModel:          model.IdModel{Id: 77},
				Platform:         "linux",
				AppName:          "rustqs",
				Version:          "1.2.3",
				GithubRunId:      88,
				GithubArtifactID: 99,
			},
			files: map[string]string{
				"a.bin":            "first",
				"custom_.txt":      "private-settings",
				"rustqs-1.2.3.deb": "deb-payload",
			},
			digest: "be8897776b6902d196cdcdeebd05a863436ac8a2feddd59b4bf71e53d20a34fb",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			newCustomPersistenceDB(t)
			dir := BuildOutputDir(tc.build.Id)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatalf("create output: %v", err)
			}
			for name, contents := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}
			enumerated, err := enumerateOutputFiles(dir, tc.build)
			if err != nil {
				t.Fatalf("enumerate output: %v", err)
			}
			_, got, _, err := publishedOutputDigest(context.Background(), tc.build, enumerated, func(_ context.Context, name string) (io.ReadCloser, int64, error) {
				return openLocalOutputFile(dir, name)
			})
			if err != nil {
				t.Fatalf("digest: %v", err)
			}
			if got != tc.digest {
				t.Fatalf("digest = %q, want independent golden %q", got, tc.digest)
			}
		})
	}
}

func TestRecordPublishedOutputReusesMatchingMarker(t *testing.T) {
	build, db := newPublicationBuild(t)
	store := withTestArtifactStore(t, t.TempDir(), true)
	manifest := producerManifestForBuild(build, map[string]string{"rustqs.exe": "published"})
	var files []OutputFile
	_, digest, err := publishedOutputManifestCapture(BuildOutputDir(build.Id), build, &files)
	if err != nil {
		t.Fatalf("compute digest: %v", err)
	}
	putTestPublicationMarker(t, store, build, digest, files)

	if err := (&CustomBuildService{}).RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err != nil {
		t.Fatalf("RecordPublishedOutput() error = %v", err)
	}
	var stored model.CustomBuild
	if err := db.First(&stored, build.Id).Error; err != nil {
		t.Fatalf("read build: %v", err)
	}
	if stored.PublicationRecordedAt <= 0 || !publishedDigestMatches(stored.PublishedDigest, digest) {
		t.Fatalf("matching marker was not recorded on the row: %#v", stored)
	}
}

func TestRecordPublishedOutputRetriesAfterMarkerWriteFailure(t *testing.T) {
	build, db := newPublicationBuild(t)
	markerKey := publishedOutputMarkerKey(build.Id)
	store := &recordingArtifactStore{
		Store:  withTestArtifactStore(t, t.TempDir(), true),
		failOn: markerKey,
	}
	ArtifactStoreFor = func() (artifactstore.Store, error) { return store, nil }
	manifest := producerManifestForBuild(build, map[string]string{"rustqs.exe": "published"})

	if err := (&CustomBuildService{}).RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err == nil {
		t.Fatal("RecordPublishedOutput() error = nil for the failed marker write")
	}
	var stored model.CustomBuild
	if err := db.First(&stored, build.Id).Error; err != nil {
		t.Fatalf("read build: %v", err)
	}
	if stored.PublicationRecordedAt != 0 || stored.PublishedDigest != "" {
		t.Fatalf("failed marker write stored publication proof: %#v", stored)
	}
	if _, _, err := store.Open(context.Background(), markerKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker after failed write = %v, want absent", err)
	}
	if _, _, err := store.Open(context.Background(), artifactOutputPrefix(build.Id)+"/rustqs.exe"); err != nil {
		t.Fatalf("promoted output missing after marker failure: %v", err)
	}

	if err := (&CustomBuildService{}).RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err != nil {
		t.Fatalf("retry RecordPublishedOutput() error = %v", err)
	}
	if err := db.First(&stored, build.Id).Error; err != nil {
		t.Fatalf("read retried build: %v", err)
	}
	if stored.PublicationRecordedAt <= 0 || !validPublishedDigest(stored.PublishedDigest) {
		t.Fatalf("retry did not store publication proof: %#v", stored)
	}
	if _, _, err := store.Open(context.Background(), markerKey); err != nil {
		t.Fatalf("marker after retry: %v", err)
	}
}

type failingDeleteArtifactStore struct {
	artifactstore.Store
}

func (s failingDeleteArtifactStore) DeletePrefix(context.Context, string) error {
	return errors.New("simulated artifact store delete failure")
}

func TestCustomBuildDeleteReturnsCleanupPendingOnStoreFailure(t *testing.T) {
	db := newCustomPersistenceDB(t)
	build := &model.CustomBuild{Status: model.CustomBuildStatusDone}
	if err := db.Create(build).Error; err != nil {
		t.Fatalf("create build: %v", err)
	}
	base := withTestArtifactStore(t, t.TempDir(), true)
	ArtifactStoreFor = func() (artifactstore.Store, error) {
		return failingDeleteArtifactStore{Store: base}, nil
	}

	err := (&CustomBuildService{}).Delete(build)
	var pending *CustomBuildCleanupPending
	if !errors.As(err, &pending) {
		t.Fatalf("Delete() error = %v, want CustomBuildCleanupPending", err)
	}
	if rowErr := db.First(&model.CustomBuild{}, build.Id).Error; !errors.Is(rowErr, gorm.ErrRecordNotFound) {
		t.Fatalf("database row after authoritative delete = %v, want not found", rowErr)
	}
}

func TestValidatePublishedOutputProofRejectsMarkerOutsideProducerManifest(t *testing.T) {
	newCustomPersistenceDB(t)
	build := &model.CustomBuild{
		IdModel:            model.IdModel{Id: 31},
		Status:             model.CustomBuildStatusExtracting,
		Platform:           "windows",
		AppName:            "rustqs",
		Version:            "1.2.3",
		BuildRef:           strings.Repeat("a", 40),
		SourceTag:          "1.2.3",
		AssetsRelease:      "offline-assets-1.2.3",
		AssetsReleaseID:    12,
		GithubRunId:        55,
		GithubProvider:     "github",
		GithubRepo:         "owner/repo",
		GithubWorkflow:     "workflow.yml",
		WorkflowSelector:   "rustqs/workflows",
		GithubRef:          strings.Repeat("b", 40),
		GithubSourceSha:    strings.Repeat("b", 40),
		GithubArtifactName: "artifact",
		GithubArtifactID:   66,
		GithubRunUrl:       "https://api.github.com/repos/owner/repo/actions/runs/55",
		GithubHtmlUrl:      "https://github.com/owner/repo/actions/runs/55",
	}
	manifest := producerManifestForBuild(build, map[string]string{"rustqs.exe": "binary"})
	build.ProducerManifestJSON, _ = manifest.StoredJSON()

	store := withTestArtifactStore(t, t.TempDir(), true)
	putTestStoreFile(t, store, artifactOutputPrefix(build.Id)+"/extra.dll", "extra")
	putTestStoreFile(t, store, artifactOutputPrefix(build.Id)+"/rustqs.exe", "binary")
	markerFiles := []OutputFile{
		testOutputFile("extra.dll", "extra"),
		testOutputFile("rustqs.exe", "binary"),
	}
	putTestPublicationMarker(t, store, build, strings.Repeat("a", 64), markerFiles)

	source, err := OutputSourceForBuild(build)
	if err != nil {
		t.Fatalf("OutputSourceForBuild: %v", err)
	}
	_, digest, _, err := publishedOutputDigestFromSource(context.Background(), build, source)
	if err != nil {
		t.Fatalf("source digest: %v", err)
	}
	build.PublicationRecordedAt = 1
	build.PublishedDigest = digest

	if _, err := ValidatePublishedOutputProof(build); err == nil {
		t.Fatal("ValidatePublishedOutputProof accepted a marker outside the producer manifest")
	}
}

func TestArtifactStoreSharesOutputRoot(t *testing.T) {
	previousConfig := global.Config
	previousDir := BuildOutputDir
	t.Cleanup(func() {
		global.Config = previousConfig
		BuildOutputDir = previousDir
	})
	root := t.TempDir()
	global.Config.Storage = config.Storage{
		Type:  config.StorageTypeLocal,
		Local: config.StorageLocal{Root: root},
	}
	BuildOutputDir = func(uint) string { return filepath.Join(root, "output", "1") }
	if !artifactStoreSharesOutputRoot() {
		t.Fatal("equal store and output roots were not detected")
	}
	other := t.TempDir()
	BuildOutputDir = func(uint) string { return filepath.Join(other, "output", "1") }
	if artifactStoreSharesOutputRoot() {
		t.Fatal("different store and output roots were treated as equal")
	}
}

func TestBucketOnlyStorageIsS3AcrossStorageOwners(t *testing.T) {
	previousConfig := global.Config
	t.Cleanup(func() { global.Config = previousConfig })
	global.Config.Storage = config.Storage{S3: config.StorageS3{Bucket: "artifacts"}}

	if !ArtifactStoreIsRemote() {
		t.Fatal("bucket-only storage was not reported as remote")
	}
	if got, want := BuildOutputDir(3), filepath.Join(config.DefaultStorageLocalRoot, "output", "3"); got != want {
		t.Fatalf("BuildOutputDir(3) = %q, want %q", got, want)
	}
	if !artifactStoreSharesOutputRoot() {
		t.Fatal("bucket-only scratch root did not match the build output root")
	}

	previousConstructor := newS3ArtifactStore
	t.Cleanup(func() { newS3ArtifactStore = previousConstructor })
	resetS3ArtifactStoreCache := func() {
		s3ArtifactStoreCache.Lock()
		s3ArtifactStoreCache.config = artifactstore.S3Config{}
		s3ArtifactStoreCache.store = nil
		s3ArtifactStoreCache.set = false
		s3ArtifactStoreCache.Unlock()
	}
	resetS3ArtifactStoreCache()
	t.Cleanup(resetS3ArtifactStoreCache)
	called := false
	newS3ArtifactStore = func(context.Context, artifactstore.S3Config) (artifactstore.Store, error) {
		called = true
		return nil, nil
	}
	if _, err := artifactStore(context.Background(), global.Config.Storage); err != nil {
		t.Fatalf("artifactStore: %v", err)
	}
	if !called {
		t.Fatal("bucket-only storage did not select the S3 artifact store")
	}
}

func TestS3ArtifactStoreDoesNotSerializeConstruction(t *testing.T) {
	previousConstructor := newS3ArtifactStore
	t.Cleanup(func() { newS3ArtifactStore = previousConstructor })
	reset := func() {
		s3ArtifactStoreCache.Lock()
		s3ArtifactStoreCache.config = artifactstore.S3Config{}
		s3ArtifactStoreCache.store = nil
		s3ArtifactStoreCache.set = false
		s3ArtifactStoreCache.Unlock()
	}
	reset()
	t.Cleanup(reset)

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls int32
	newS3ArtifactStore = func(context.Context, artifactstore.S3Config) (artifactstore.Store, error) {
		atomic.AddInt32(&calls, 1)
		entered <- struct{}{}
		<-release
		return nil, nil
	}
	cfg := artifactstore.S3Config{Endpoint: "http://minio:9000", Bucket: "artifacts"}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = s3ArtifactStore(context.Background(), cfg)
	}()
	<-entered
	go func() {
		defer wg.Done()
		_, _ = s3ArtifactStore(context.Background(), cfg)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("second construction serialized behind the slow first constructor")
	}
	close(release)
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("constructor calls = %d, want 2 concurrent calls", got)
	}
}

type blockingOpenStore struct {
	artifactstore.Store
}

func (s blockingOpenStore) Open(ctx context.Context, _ string) (io.ReadCloser, int64, error) {
	<-ctx.Done()
	return nil, 0, ctx.Err()
}

func TestActiveForHonorsCanceledContext(t *testing.T) {
	newSoftwareReleaseTestDB(t)
	build := newSoftwareReleaseCandidate(t, "", 0)
	approveRelease(t, build.Id, "capabilitycancel01", false)
	previous := ArtifactStoreFor
	ArtifactStoreFor = func() (artifactstore.Store, error) { return blockingOpenStore{}, nil }
	t.Cleanup(func() { ArtifactStoreFor = previous })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, err := (&SoftwareReleaseService{}).ActiveFor(ctx, "capabilitycancel01", "windows"); err == nil {
		t.Fatal("ActiveFor() error = nil for a canceled context")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("ActiveFor took %v after cancellation", elapsed)
	}
}

func TestBuildOutputDirDerivesFromStorageRoot(t *testing.T) {
	previous := global.Config.Storage.Local.Root
	t.Cleanup(func() { global.Config.Storage.Local.Root = previous })

	root := t.TempDir()
	global.Config.Storage.Local.Root = root
	if got, want := BuildOutputDir(42), filepath.Join(root, "output", "42"); got != want {
		t.Fatalf("BuildOutputDir(42) = %q, want %q", got, want)
	}
	global.Config.Storage.Local.Root = ""
	if got, want := BuildOutputDir(7), filepath.Join(config.DefaultStorageLocalRoot, "output", "7"); got != want {
		t.Fatalf("BuildOutputDir(7) with empty root = %q, want %q", got, want)
	}
}

func TestLocalArtifactStoreIsCached(t *testing.T) {
	root := t.TempDir()
	first, err := localArtifactStore(root)
	if err != nil {
		t.Fatalf("first local store: %v", err)
	}
	second, err := localArtifactStore(root)
	if err != nil {
		t.Fatalf("second local store: %v", err)
	}
	if first != second {
		t.Fatal("the local store was rebuilt for the same root")
	}
	other, err := localArtifactStore(t.TempDir())
	if err != nil {
		t.Fatalf("other local store: %v", err)
	}
	if other == first {
		t.Fatal("a different root reused the cached local store")
	}
}

func TestRemotePublicationRemovesLocalOutput(t *testing.T) {
	build, _ := newPublicationBuild(t)
	withTestArtifactStore(t, t.TempDir(), true)
	manifest := producerManifestForBuild(build, map[string]string{"rustqs.exe": "published"})
	if err := (&CustomBuildService{}).RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err != nil {
		t.Fatalf("RecordPublishedOutput: %v", err)
	}
	if _, err := os.Stat(BuildOutputDir(build.Id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local output after remote publication = %v, want removed", err)
	}
	// The store proof alone makes a retry idempotent after the local copy is gone.
	if err := (&CustomBuildService{}).RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err != nil {
		t.Fatalf("retry after local removal: %v", err)
	}
}

type failingPutStore struct {
	artifactstore.Store
}

func (s failingPutStore) Put(context.Context, string, io.Reader, int64) (string, error) {
	return "", errors.New("simulated put failure")
}

type customOpenFailingStore struct {
	artifactstore.Store
}

func (s customOpenFailingStore) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if strings.HasSuffix(key, "/custom_.txt") {
		return nil, 0, errors.New("simulated get failure")
	}
	return s.Store.Open(ctx, key)
}

func TestSoftwareReleaseApproveClassifiesStoreFailures(t *testing.T) {
	t.Run("put", func(t *testing.T) {
		newSoftwareReleaseTestDB(t)
		build := newSoftwareReleaseCandidate(t, "", 0)
		store, err := ArtifactStoreFor()
		if err != nil {
			t.Fatalf("artifact store: %v", err)
		}
		if err := store.DeletePrefix(context.Background(), artifactStatePrefix(build.Id)); err != nil {
			t.Fatalf("remove marker: %v", err)
		}
		previous := ArtifactStoreFor
		ArtifactStoreFor = func() (artifactstore.Store, error) { return failingPutStore{Store: store}, nil }
		t.Cleanup(func() { ArtifactStoreFor = previous })

		_, err = (&SoftwareReleaseService{}).Approve(build.Id, "capabilitystoreput01", softwareReleaseOperator(), false)
		if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorUnavailable) {
			t.Fatalf("Approve(put failure) error = %v, want typed unavailable", err)
		}
	})

	t.Run("get object", func(t *testing.T) {
		newSoftwareReleaseTestDB(t)
		build := newSoftwareReleaseCandidate(t, "", 0)
		store, err := ArtifactStoreFor()
		if err != nil {
			t.Fatalf("artifact store: %v", err)
		}
		previous := ArtifactStoreFor
		ArtifactStoreFor = func() (artifactstore.Store, error) { return customOpenFailingStore{Store: store}, nil }
		t.Cleanup(func() { ArtifactStoreFor = previous })

		_, err = (&SoftwareReleaseService{}).Approve(build.Id, "capabilitystoreget01", softwareReleaseOperator(), false)
		if !IsSoftwareReleaseErrorKind(err, SoftwareReleaseErrorUnavailable) {
			t.Fatalf("Approve(get failure) error = %v, want typed unavailable", err)
		}
	})
}
