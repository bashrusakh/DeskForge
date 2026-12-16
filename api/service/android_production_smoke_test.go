package service

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/model"
)

// Exercise the actual production service chain against a hermetic GitHub
// transport. This does not claim that a real Android APK has been built.
func TestAndroidProductionPrepareCreateAndDispatch(t *testing.T) {
	resetVersionCatalogCache()
	db, sqlDB := newGithubConfigTestDB(t)
	previousDB := DB
	DB = db
	t.Cleanup(func() {
		DB = previousDB
		_ = sqlDB.Close()
		resetVersionCatalogCache()
	})
	if err := db.Create(&model.GithubBuildConfig{
		IdModel:                     model.IdModel{Id: 1},
		Repo:                        "owner/repo",
		Token:                       "github_pat_test",
		PayloadKey:                  "payload-key",
		Branch:                      "refs/tags/workflow-v1",
		WorkflowRefApproved:         true,
		WorkflowRefProviderVerified: true,
		WorkflowRefApprovalSHA:      strings.Repeat("b", 40),
	}).Error; err != nil {
		t.Fatalf("seed GitHub config: %v", err)
	}
	buildRef := strings.Repeat("a", 40)
	const appID = "com.example.deskforge"
	var dispatches int
	withGithubTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/repos/owner/repo/rulesets":
			return githubResponse(http.StatusOK, testRulesetSummaryResponse(), nil), nil
		case "/repos/owner/repo/rulesets/1":
			return githubResponse(http.StatusOK, testProtectedRulesetResponse("workflow-*"), nil), nil
		case "/repos/owner/repo/git/ref/tags/workflow-v1":
			return githubResponse(http.StatusOK, `{"ref":"refs/tags/workflow-v1","object":{"sha":"`+strings.Repeat("a", 40)+`","type":"tag"}}`, nil), nil
		case "/repos/owner/repo/git/tags/" + strings.Repeat("a", 40):
			return githubResponse(http.StatusOK, `{"sha":"`+strings.Repeat("a", 40)+`","object":{"sha":"`+strings.Repeat("b", 40)+`","type":"commit"},"verification":{"verified":true,"reason":"valid"}}`, nil), nil
		case "/repos/owner/repo/contents/.github/workflows/rustqs-android.yml":
			if req.URL.Query().Get("ref") != strings.Repeat("b", 40) {
				t.Fatalf("workflow readiness ref = %q, want immutable workflow SHA", req.URL.Query().Get("ref"))
			}
			return githubResponse(http.StatusOK, testWorkflowFileResponse("rustqs-android.yml"), nil), nil
		case "/repos/owner/repo/actions/workflows/rustqs-android.yml":
			return githubResponse(http.StatusOK, testWorkflowStateResponse(), nil), nil
		case "/repos/owner/repo/releases":
			return githubResponse(http.StatusOK, `[{"id":12,"tag_name":"offline-assets-1.2.3"}]`, nil), nil
		case "/repos/owner/repo/releases/12":
			return githubResponse(http.StatusOK, testReleaseDetails(12, "offline-assets-1.2.3"), nil), nil
		case "/repos/owner/repo/git/ref/tags/1.2.3":
			return githubResponse(http.StatusOK, `{"ref":"refs/tags/1.2.3","object":{"sha":"`+buildRef+`","type":"commit"}}`, nil), nil
		case "/repos/owner/repo/git/ref/heads/workflow-v1":
			return githubResponse(http.StatusNotFound, `{"message":"branch not found"}`, nil), nil
		case "/repos/owner/repo/actions/workflows/rustqs-android.yml/dispatches":
			dispatches++
			if req.Method != http.MethodPost || req.Header.Get("X-GitHub-Api-Version") != ghWorkflowDispatchAPIVersion {
				t.Fatal("unexpected Android dispatch method or API version")
			}
			var body struct {
				Ref    string            `json:"ref"`
				Inputs map[string]string `json:"inputs"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatalf("decode dispatch: %v", err)
			}
			if body.Ref != "workflow-v1" || body.Inputs["workflow_sha"] != strings.Repeat("b", 40) {
				t.Fatal("Android dispatch did not bind the approved selector and SHA")
			}
			payload, err := decryptTestPayload(body.Inputs["enc_payload"], "payload-key")
			if err != nil {
				t.Fatalf("decrypt Android payload: %v", err)
			}
			for field, want := range map[string]string{
				"android_app_id": appID,
				"app_name": "rustqs",
				"server": "id.example",
				"key": validRustDeskPublicKey,
				"version": "1.2.3",
				"source_sha": buildRef,
				"workflow_sha": strings.Repeat("b", 40),
				"workflow_repo": "owner/repo",
			} {
				if payload[field] != want {
					t.Fatalf("unexpected Android payload field %s", field)
				}
			}
			return githubResponse(http.StatusOK, `{"workflow_run_id":12345,"run_url":"https://api.github.com/repos/owner/repo/actions/runs/12345","html_url":"https://github.com/owner/repo/actions/runs/12345"}`, nil), nil
		default:
			return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
		}
	}))

	prepared, err := (&GithubBuildConfigService{}).PrepareBuild(context.Background(), string(PlatformAndroid), "1.2.3")
	if err != nil {
		t.Fatalf("PrepareBuild() error = %v", err)
	}
	if prepared.Identity.Repo != "owner/repo" || prepared.Identity.BuildRef != buildRef || prepared.Identity.SourceTag != "1.2.3" || prepared.Identity.WorkflowRef != "refs/tags/workflow-v1" || prepared.Identity.WorkflowSHA != strings.Repeat("b", 40) {
		t.Fatalf("prepared identity = %#v, want catalog-resolved identity", prepared.Identity)
	}
	build := &model.CustomBuild{
		Name:       "Android smoke",
		Platform:   string(PlatformAndroid),
		Version:    "1.2.3",
		AppName:    "rustqs",
		Status:     model.CustomBuildStatusPending,
		CustomJson: `{"android_app_id":"` + appID + `","server_ip":"id.example","key":"` + validRustDeskPublicKey + `"}`,
	}
	normalized, err := (&CustomBuildService{}).CreateNormalizedWithIdentity(build, prepared.Identity)
	if err != nil {
		t.Fatalf("create Android build: %v", err)
	}
	var stored model.CustomBuild
	if err := db.First(&stored, build.Id).Error; err != nil {
		t.Fatalf("read Android build: %v", err)
	}
	if stored.Platform != string(PlatformAndroid) || stored.Status != model.CustomBuildStatusPending ||
		stored.BuildRef != prepared.Identity.BuildRef || stored.GithubRef != prepared.Identity.WorkflowSHA ||
		stored.WorkflowSelector != prepared.Identity.WorkflowRef || stored.AssetsReleaseID != prepared.Identity.AssetsRelease.ID {
		t.Fatal("persisted Android build lost platform, state or catalog identity")
	}
	var custom map[string]any
	if err := json.Unmarshal([]byte(stored.CustomJson), &custom); err != nil || custom["android_app_id"] != appID {
		t.Fatalf("persisted Android app ID missing: %v", err)
	}
	result, err := (&GithubBuildConfigService{}).DispatchBuild(context.Background(), prepared.Config.ProviderConfig(), prepared.Identity, stored.Platform, normalized.DispatchParams)
	if err != nil {
		t.Fatalf("dispatch Android build: %v", err)
	}
	if result == nil || result.WorkflowRunID != 12345 || dispatches != 1 {
		t.Fatalf("expected exactly one Android dispatch and its run ID, got %d calls, result %v", dispatches, result)
	}
}
