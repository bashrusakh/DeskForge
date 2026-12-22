package admin

import (
	"archive/zip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/artifactstore"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// TestCustomBuildDownloadReadsStoreBackedOutput publishes a build into a store,
// removes the local output, and verifies that the download still serves the
// redacted archive with its integrity headers.
func TestCustomBuildDownloadReadsStoreBackedOutput(t *testing.T) {
	withTestOutputRoot(t)
	db, sqlDB := newAdminProvenanceDB(t)
	previousGlobalDB, previousServiceDB, previousServices := global.DB, service.DB, service.AllService
	previousLogger := global.Logger
	global.DB = db
	service.DB = db
	global.Logger = logger.Discard()
	service.AllService = &service.Service{CustomBuildService: &service.CustomBuildService{}}
	t.Cleanup(func() {
		global.DB = previousGlobalDB
		service.DB = previousServiceDB
		service.AllService = previousServices
		global.Logger = previousLogger
		_ = sqlDB.Close()
	})

	build := &model.CustomBuild{
		Status:               model.CustomBuildStatusExtracting,
		Platform:             "windows",
		AppName:              "rustqs",
		Version:              "1.2.3",
		DownloadKey:          "capability-secret",
		DownloadKeyExpiresAt: time.Now().Add(time.Hour).Unix(),
		BuildRef:             strings.Repeat("a", 40),
		SourceTag:            "1.2.3",
		AssetsRelease:        "offline-assets-1.2.3",
		AssetsReleaseID:      12,
		GithubRunId:          901,
		GithubProvider:       "github",
		GithubRepo:           "owner/repo",
		GithubWorkflow:       "workflow.yml",
		WorkflowSelector:     "rustqs/workflows",
		GithubRef:            strings.Repeat("a", 40),
		GithubArtifactName:   "artifact",
		GithubArtifactID:     42,
		GithubRunUrl:         "https://api.github.com/repos/owner/repo/actions/runs/901",
		GithubHtmlUrl:        "https://github.com/owner/repo/actions/runs/901",
	}
	prepareAdminBuildProvenance(build)
	setAdminWindowsProducerManifest(t, build, "binary")
	var manifest service.ProducerManifest
	if err := json.Unmarshal([]byte(build.ProducerManifestJSON), &manifest); err != nil {
		t.Fatalf("decode producer manifest: %v", err)
	}
	manifest.PrivateFilenames = []string{"custom_.txt"}
	storedManifest, err := manifest.StoredJSON()
	if err != nil {
		t.Fatalf("store producer manifest: %v", err)
	}
	build.ProducerManifestJSON = storedManifest
	if err := db.Create(build).Error; err != nil {
		t.Fatalf("create build: %v", err)
	}

	outDir := customBuildOutputDir(build.Id)
	if err := os.MkdirAll(outDir, 0700); err != nil {
		t.Fatalf("create build output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "rustqs.exe"), []byte("binary"), 0600); err != nil {
		t.Fatalf("write executable: %v", err)
	}
	privatePayload := base64.StdEncoding.EncodeToString([]byte(
		`{"conn-type":"outgoing","password":"password-secret","default-settings":{"allow-hide-cm":"Y","verification-method":"use-permanent-password","enable-audio":"Y"}}`,
	))
	if err := os.WriteFile(filepath.Join(outDir, "custom_.txt"), []byte(privatePayload), 0600); err != nil {
		t.Fatalf("write custom_.txt: %v", err)
	}

	store, err := artifactstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatalf("open test artifact store: %v", err)
	}
	previousStore, previousRemote := service.ArtifactStoreFor, service.ArtifactStoreIsRemote
	service.ArtifactStoreFor = func() (artifactstore.Store, error) { return store, nil }
	service.ArtifactStoreIsRemote = func() bool { return true }
	t.Cleanup(func() {
		service.ArtifactStoreFor = previousStore
		service.ArtifactStoreIsRemote = previousRemote
	})
	if err := service.AllService.CustomBuildService.RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID); err != nil {
		t.Fatalf("RecordPublishedOutput() error = %v", err)
	}
	if err := db.Model(&model.CustomBuild{}).Where("id = ?", build.Id).Update("status", model.CustomBuildStatusDone).Error; err != nil {
		t.Fatalf("mark build done: %v", err)
	}
	// Only the artifact store may serve the download now.
	if err := os.RemoveAll(outDir); err != nil {
		t.Fatalf("remove local output: %v", err)
	}

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/admin/custom_build/download/%d", build.Id), nil)
	c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(build.Id)}}
	(&CustomBuild{}).DownloadByID(c)

	if recorder.Code != http.StatusOK {
		t.Fatalf("DownloadByID() status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Length"); got != fmt.Sprint(recorder.Body.Len()) {
		t.Fatalf("Content-Length = %q, want %d", got, recorder.Body.Len())
	}
	if recorder.Header().Get("X-DeskForge-Archive-SHA256") == "" || recorder.Header().Get("X-DeskForge-Archive-SHA256-Scope") != downloadArchiveDigestScope {
		t.Fatalf("archive integrity headers = %#v, want digest and scope", recorder.Header())
	}
	archive, err := zip.NewReader(strings.NewReader(recorder.Body.String()), int64(recorder.Body.Len()))
	if err != nil {
		t.Fatalf("response is not a ZIP archive: %v", err)
	}
	entries := make(map[string]string, len(archive.File))
	for _, entry := range archive.File {
		reader, openErr := entry.Open()
		if openErr != nil {
			t.Fatalf("open archive entry %q: %v", entry.Name, openErr)
		}
		contents, readErr := io.ReadAll(reader)
		closeErr := reader.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("read archive entry %q: read=%v close=%v", entry.Name, readErr, closeErr)
		}
		entries[entry.Name] = string(contents)
	}
	if entries["rustqs.exe"] != "binary" {
		t.Fatalf("archive executable = %q, want binary", entries["rustqs.exe"])
	}
	publicCustom, exists := entries["custom_.txt"]
	if !exists {
		t.Fatalf("archive omitted public custom_.txt: %#v", entries)
	}
	decoded, decodeErr := base64.StdEncoding.DecodeString(publicCustom)
	if decodeErr != nil {
		t.Fatalf("public custom_.txt is not base64: %v", decodeErr)
	}
	if strings.Contains(string(decoded), "password-secret") || strings.Contains(string(decoded), "allow-hide-cm") {
		t.Fatalf("public custom_.txt leaked private settings: %s", decoded)
	}
}

// TestPublishRecoversStoreMarkerWhenLocalOutputIsAbsent covers a crash between
// the store marker Put and the guarded database marker update: on resume the
// local directory is gone but the store marker proves the output. The freshly
// extracted staging directory is restored by rename and the existing guarded
// update records the marker.
func TestPublishRecoversStoreMarkerWhenLocalOutputIsAbsent(t *testing.T) {
	withTestOutputRoot(t)
	db, sqlDB := newAdminProvenanceDB(t)
	previousGlobalDB, previousServiceDB, previousServices := global.DB, service.DB, service.AllService
	previousLogger := global.Logger
	global.DB = db
	service.DB = db
	global.Logger = logger.Discard()
	service.AllService = &service.Service{CustomBuildService: &service.CustomBuildService{}}
	t.Cleanup(func() {
		global.DB = previousGlobalDB
		service.DB = previousServiceDB
		service.AllService = previousServices
		global.Logger = previousLogger
		_ = sqlDB.Close()
	})

	build := &model.CustomBuild{
		Status:             model.CustomBuildStatusExtracting,
		Platform:           "windows",
		AppName:            "rustqs",
		Version:            "1.2.3",
		BuildRef:           strings.Repeat("a", 40),
		SourceTag:          "1.2.3",
		AssetsRelease:      "offline-assets-1.2.3",
		AssetsReleaseID:    12,
		GithubRunId:        901,
		GithubProvider:     "github",
		GithubRepo:         "owner/repo",
		GithubWorkflow:     "workflow.yml",
		GithubRef:          strings.Repeat("a", 40),
		GithubArtifactName: "artifact",
		GithubArtifactID:   42,
		GithubRunUrl:       "https://api.github.com/repos/owner/repo/actions/runs/901",
		GithubHtmlUrl:      "https://github.com/owner/repo/actions/runs/901",
	}
	prepareAdminBuildProvenance(build)
	setAdminWindowsProducerManifest(t, build, "binary")
	if err := db.Create(build).Error; err != nil {
		t.Fatalf("create build: %v", err)
	}
	var manifest service.ProducerManifest
	if err := json.Unmarshal([]byte(build.ProducerManifestJSON), &manifest); err != nil {
		t.Fatalf("decode producer manifest: %v", err)
	}

	outDir := customBuildOutputDir(build.Id)
	if err := os.MkdirAll(outDir, 0700); err != nil {
		t.Fatalf("create build output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "rustqs.exe"), []byte("binary"), 0600); err != nil {
		t.Fatalf("write executable: %v", err)
	}

	store, err := artifactstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatalf("open test artifact store: %v", err)
	}
	previousStore, previousRemote := service.ArtifactStoreFor, service.ArtifactStoreIsRemote
	service.ArtifactStoreFor = func() (artifactstore.Store, error) { return store, nil }
	service.ArtifactStoreIsRemote = func() bool { return true }
	t.Cleanup(func() {
		service.ArtifactStoreFor = previousStore
		service.ArtifactStoreIsRemote = previousRemote
	})

	if err := service.AllService.CustomBuildService.RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err != nil {
		t.Fatalf("RecordPublishedOutput() error = %v", err)
	}
	// The crash window: the store marker exists but the row has no proof.
	if err := db.Model(&model.CustomBuild{}).Where("id = ?", build.Id).Updates(map[string]any{
		"publication_recorded_at": 0,
		"published_digest":        "",
	}).Error; err != nil {
		t.Fatalf("clear database marker: %v", err)
	}
	build.PublicationRecordedAt = 0
	build.PublishedDigest = ""
	if err := os.RemoveAll(outDir); err != nil {
		t.Fatalf("remove local output: %v", err)
	}

	archive := makeArtifactZip(t, map[string]string{
		"rustqs.exe":   "binary",
		"manifest.txt": build.ProducerManifestJSON,
	})
	if _, _, err := publishDownloadedArtifactWithManifest(build, archive, true); err != nil {
		t.Fatalf("publishDownloadedArtifactWithManifest() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "rustqs.exe")); err != nil {
		t.Fatalf("restored output missing: %v", err)
	}

	if err := recordPublishedOutputWithManifest(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err != nil {
		t.Fatalf("recordPublishedOutputWithManifest() error = %v", err)
	}
	var stored model.CustomBuild
	if err := db.First(&stored, build.Id).Error; err != nil {
		t.Fatalf("read recovered build: %v", err)
	}
	if stored.PublicationRecordedAt <= 0 || stored.PublishedDigest == "" {
		t.Fatalf("recovery did not record the database marker: %#v", stored)
	}
}
