package admin

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestSoftwareReleaseRoutesRequireAdminPrivilege(t *testing.T) {
	previousServices := service.AllService
	previousLogger, previousLocalizer := global.Logger, global.Localizer
	t.Cleanup(func() {
		service.AllService = previousServices
		global.Logger = previousLogger
		global.Localizer = previousLocalizer
	})
	global.Localizer = testManifestLocalizer
	global.Logger = logger.Discard()
	service.AllService = &service.Service{UserService: &service.UserService{}}

	for _, tc := range []struct {
		name string
		user *model.User
	}{
		{name: "missing user"},
		{name: "non-admin", user: &model.User{Role: model.RoleSelfService}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := newSoftwareReleaseRouter(tc.user)
			for _, request := range []struct {
				method string
				path   string
				body   string
			}{
				{http.MethodGet, "/api/admin/custom_build/releases", ""},
				{http.MethodPost, "/api/admin/custom_build/release/approve", `{"build_id":1,"channel":"ChannelStable0001"}`},
				{http.MethodPost, "/api/admin/custom_build/release/revoke", `{"channel":"ChannelStable0001","platform":"windows"}`},
			} {
				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(request.method, request.path, strings.NewReader(request.body))
				if request.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				router.ServeHTTP(recorder, req)
				if recorder.Code != http.StatusOK {
					t.Fatalf("%s %s HTTP status = %d, want legacy 200 envelope", request.method, request.path, recorder.Code)
				}
				var envelope struct {
					Code int `json:"code"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
					t.Fatalf("%s %s response JSON: %v", request.method, request.path, err)
				}
				if envelope.Code != 403 {
					t.Fatalf("%s %s response code = %d, want 403", request.method, request.path, envelope.Code)
				}
			}
		})
	}
}

// TestSoftwareReleaseAdminLifecycleIsRedacted runs approve, list and revoke
// through the admin router and checks that the response never carries the raw
// build settings, the permanent password, a download key or a store path.
func TestSoftwareReleaseAdminLifecycleIsRedacted(t *testing.T) {
	withTestOutputRoot(t)
	db, sqlDB := newAdminProvenanceDB(t)
	if err := db.AutoMigrate(&model.SoftwareRelease{}); err != nil {
		t.Fatalf("migrate release model: %v", err)
	}
	previousGlobalDB, previousServiceDB := global.DB, service.DB
	previousServices := service.AllService
	previousLogger, previousLocalizer := global.Logger, global.Localizer
	previousValidator := global.Validator
	global.ApiInitValidator()
	t.Cleanup(func() {
		global.DB = previousGlobalDB
		service.DB = previousServiceDB
		service.AllService = previousServices
		global.Logger = previousLogger
		global.Localizer = previousLocalizer
		global.Validator = previousValidator
		_ = sqlDB.Close()
	})
	global.DB = db
	service.DB = db
	global.Logger = logger.Discard()
	global.Localizer = testManifestLocalizer
	service.AllService = &service.Service{
		UserService:            &service.UserService{},
		CustomBuildService:     &service.CustomBuildService{},
		SoftwareReleaseService: &service.SoftwareReleaseService{},
	}
	build := newAdminReleasableBuild(t, db)

	router := newSoftwareReleaseRouter(&model.User{IdModel: model.IdModel{Id: 7}, Role: model.RoleAdmin})
	approveBody := []byte(`{"build_id":` + strconv.FormatUint(uint64(build.Id), 10) + `,"channel":"ChannelStable0001"}`)
	approve := httptest.NewRecorder()
	approveRequest := httptest.NewRequest(http.MethodPost, "/api/admin/custom_build/release/approve", bytes.NewReader(approveBody))
	approveRequest.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(approve, approveRequest)
	if approve.Code != http.StatusOK {
		t.Fatalf("approve HTTP status = %d, body=%s", approve.Code, approve.Body.String())
	}
	var approvalEnvelope struct {
		Code int `json:"code"`
		Data struct {
			Release struct {
				BuildId   uint                         `json:"build_id"`
				Channel   string                       `json:"channel"`
				UpdateUrl string                       `json:"update_url"`
				State     string                       `json:"state"`
				Assets    []model.SoftwareReleaseAsset `json:"assets"`
			} `json:"release"`
		} `json:"data"`
	}
	if err := json.Unmarshal(approve.Body.Bytes(), &approvalEnvelope); err != nil {
		t.Fatalf("approve response JSON: %v", err)
	}
	if approvalEnvelope.Code != 0 || approvalEnvelope.Data.Release.BuildId != build.Id ||
		approvalEnvelope.Data.Release.Channel != "channelstable0001" ||
		approvalEnvelope.Data.Release.UpdateUrl != "/api/software/releases/latest?channel=channelstable0001&platform=windows" ||
		approvalEnvelope.Data.Release.State != model.SoftwareReleaseStateActive {
		t.Fatalf("approve response = %s", approve.Body.String())
	}
	privateRedacted := false
	for _, asset := range approvalEnvelope.Data.Release.Assets {
		if asset.Name == "custom_.txt" {
			privateRedacted = asset.Private && asset.SHA256 == ""
		}
	}
	if !privateRedacted {
		t.Fatalf("approve response did not redact the private asset digest: %s", approve.Body.String())
	}
	for _, forbidden := range []string{"router-secret", "permanent_password", "custom_json", "download_key", "rdgen-data", "state/"} {
		if strings.Contains(approve.Body.String(), forbidden) {
			t.Fatalf("approve response contains forbidden value %q: %s", forbidden, approve.Body.String())
		}
	}

	list := httptest.NewRecorder()
	router.ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/api/admin/custom_build/releases", nil))
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"channel":"channelstable0001"`) {
		t.Fatalf("list HTTP status = %d, body=%s", list.Code, list.Body.String())
	}
	for _, forbidden := range []string{"router-secret", "custom_json", "download_key", "rdgen-data"} {
		if strings.Contains(list.Body.String(), forbidden) {
			t.Fatalf("list response contains forbidden value %q: %s", forbidden, list.Body.String())
		}
	}

	revoke := httptest.NewRecorder()
	revokeRequest := httptest.NewRequest(http.MethodPost, "/api/admin/custom_build/release/revoke", strings.NewReader(`{"channel":"ChannelStable0001","platform":"windows","reason":"superseded"}`))
	revokeRequest.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(revoke, revokeRequest)
	if revoke.Code != http.StatusOK || !strings.Contains(revoke.Body.String(), `"state":"revoked"`) {
		t.Fatalf("revoke HTTP status = %d, body=%s", revoke.Code, revoke.Body.String())
	}
}

// TestSoftwareReleaseFailedMapsKinds pins the response contract for every
// release error class, including the operational 503 that is not a conflict.
func TestSoftwareReleaseFailedMapsKinds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousLogger := global.Logger
	global.Logger = logger.Discard()
	t.Cleanup(func() { global.Logger = previousLogger })

	cases := []struct {
		name string
		err  error
		want int
	}{
		{"invalid", &service.SoftwareReleaseError{Kind: service.SoftwareReleaseErrorInvalid, Err: errors.New("invalid")}, http.StatusBadRequest},
		{"not found", &service.SoftwareReleaseError{Kind: service.SoftwareReleaseErrorNotFound, Err: errors.New("missing")}, http.StatusNotFound},
		{"conflict", &service.SoftwareReleaseError{Kind: service.SoftwareReleaseErrorConflict, Err: errors.New("conflict")}, http.StatusConflict},
		{"unavailable", &service.SoftwareReleaseError{Kind: service.SoftwareReleaseErrorUnavailable, Err: errors.New("store down")}, http.StatusServiceUnavailable},
		{"internal", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			softwareReleaseFailed(c, tc.err)
			if recorder.Code != tc.want {
				t.Fatalf("HTTP status = %d, want %d; body=%s", recorder.Code, tc.want, recorder.Body.String())
			}
		})
	}
}

func newSoftwareReleaseRouter(user *model.User) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	group := router.Group("/api/admin")
	if user != nil {
		group.Use(func(c *gin.Context) {
			c.Set("curUser", user)
			c.Next()
		})
	}
	releaseGroup := group.Group("/custom_build").Use(middleware.AdminPrivilege())
	cont := &SoftwareRelease{}
	releaseGroup.GET("/releases", cont.List)
	releaseGroup.POST("/release/approve", cont.Approve)
	releaseGroup.POST("/release/revoke", cont.Revoke)
	return router
}

// newAdminReleasableBuild persists a done build whose canonical output is
// published through the artifact store, including a private custom_.txt.
func newAdminReleasableBuild(t *testing.T, db *gorm.DB) *model.CustomBuild {
	t.Helper()
	build := &model.CustomBuild{
		Status:          model.CustomBuildStatusBuilding,
		Platform:        "windows",
		AppName:         "rustqs",
		Version:         "1.2.3",
		BuildRef:        strings.Repeat("b", 40),
		SourceTag:       "1.2.3",
		AssetsRelease:   "offline-assets-1.2.3",
		AssetsReleaseID: 101,
		AssetsReleaseAssets: `[{
"id":101,"name":"windows-x64-release.zip","digest":"sha256:1111111111111111111111111111111111111111111111111111111111111111"},{
"id":102,"name":"usbmmidd_v2.zip","digest":"sha256:2222222222222222222222222222222222222222222222222222222222222222"},{
"id":103,"name":"rustdesk_printer_driver_v4-1.4.zip","digest":"sha256:3333333333333333333333333333333333333333333333333333333333333333"},{
"id":104,"name":"printer_driver_adapter.zip","digest":"sha256:4444444444444444444444444444444444444444444444444444444444444444"}]`,
		GithubProvider:     "github",
		GithubRepo:         "owner/repo",
		GithubWorkflow:     "rustqs-windows.yml",
		WorkflowSelector:   "rustqs/workflows",
		GithubRef:          strings.Repeat("a", 40),
		GithubSourceSha:    strings.Repeat("a", 40),
		GithubArtifactName: "rustqs-windows",
		GithubArtifactID:   1001,
		GithubRunId:        1001,
		GithubRunUrl:       "https://api.github.com/repos/owner/repo/actions/runs/1001",
		GithubHtmlUrl:      "https://github.com/owner/repo/actions/runs/1001",
		CustomJson:         `{"enable_audio":true,"permanent_password":"router-secret"}`,
	}
	if err := db.Create(build).Error; err != nil {
		t.Fatalf("create releasable build: %v", err)
	}
	outputDir := service.BuildOutputDir(build.Id)
	if err := os.MkdirAll(outputDir, 0700); err != nil {
		t.Fatalf("create output directory: %v", err)
	}
	privateCustom := base64.StdEncoding.EncodeToString([]byte(
		`{"conn-type":"outgoing","password":"router-secret","app-name":"rustqs","default-settings":{"enable-audio":"Y"}}`,
	))
	for name, contents := range map[string]string{"rustqs.exe": "exe", "custom_.txt": privateCustom} {
		if err := os.WriteFile(filepath.Join(outputDir, name), []byte(contents), 0600); err != nil {
			t.Fatalf("write output %q: %v", name, err)
		}
	}
	exeHash := sha256.Sum256([]byte("exe"))
	manifest := service.ProducerManifest{
		Schema:               service.ProducerManifestSchema,
		ManifestSchema:       service.ProducerManifestSchema,
		SchemaVersion:        service.ProducerManifestVersion,
		Platform:             build.Platform,
		AppName:              build.AppName,
		OutputFilenames:      []string{"rustqs.exe"},
		SourceSHA:            build.BuildRef,
		WorkflowSHA:          build.GithubRef,
		WorkflowRef:          build.WorkflowSelector,
		Version:              build.Version,
		SourceTreeSHA:        strings.Repeat("c", 40),
		Submodules:           []service.ProducerManifestSubmodule{},
		DigestScope:          service.ProducerManifestDigestScope,
		VerificationScope:    service.ProducerManifestVerificationScope,
		VerificationResult:   service.ProducerManifestVerificationResult,
		PublicationTimestamp: 1700000000,
		HandoffContract:      service.ProducerManifestHandoffContract,
		Files:                []service.ProducerManifestFile{{Name: "rustqs.exe", Size: 3, SHA256: hex.EncodeToString(exeHash[:])}},
		PrivateFilenames:     []string{"custom_.txt"},
	}
	if err := service.AllService.CustomBuildService.RecordPublishedOutput(build.Id, build.GithubRunId, build.GithubArtifactID, manifest); err != nil {
		t.Fatalf("RecordPublishedOutput() error = %v", err)
	}
	if err := db.Model(&model.CustomBuild{}).Where("id = ?", build.Id).Update("status", model.CustomBuildStatusDone).Error; err != nil {
		t.Fatalf("complete build: %v", err)
	}
	if err := db.First(build, build.Id).Error; err != nil {
		t.Fatalf("reload build: %v", err)
	}
	return build
}
