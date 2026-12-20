package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rustdesk-server/api/model"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const versionCatalogWorkflowRef = approvedTestWorkflowRef

var (
	versionCatalogWorkflowTagObjectSHA = strings.Repeat("d", 40)
	versionCatalogWorkflowSHA          = strings.Repeat("e", 40)
)

func withVersionCatalogTransport(t *testing.T, next http.RoundTripper) {
	t.Helper()
	withGithubTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/git/ref/tags/workflow-v1"):
			return githubResponse(http.StatusOK, `{"ref":"`+versionCatalogWorkflowRef+`","object":{"sha":"`+versionCatalogWorkflowTagObjectSHA+`","type":"tag"}}`, nil), nil
		case strings.HasSuffix(req.URL.Path, "/git/tags/"+versionCatalogWorkflowTagObjectSHA):
			return githubResponse(http.StatusOK, `{"sha":"`+versionCatalogWorkflowTagObjectSHA+`","object":{"sha":"`+versionCatalogWorkflowSHA+`","type":"commit"},"verification":{"verified":true,"reason":"valid"}}`, nil), nil
		default:
			return next.RoundTrip(req)
		}
	}))
}

func TestValidateGithubRepoStrictOwnerNameAllowlist(t *testing.T) {
	cases := []struct {
		name  string
		repo  string
		valid bool
	}{
		{name: "normal", repo: "owner/repo", valid: true},
		{name: "allowed punctuation", repo: "Owner.Name/repo_name-1", valid: true},
		{name: "dot in name", repo: "a-b/c.d", valid: true},
		{name: "empty", repo: "", valid: false},
		{name: "missing owner", repo: "/repo", valid: false},
		{name: "missing name", repo: "owner/", valid: false},
		{name: "missing slash", repo: "owner", valid: false},
		{name: "multiple slash", repo: "owner/repo/extra", valid: false},
		{name: "empty segment", repo: "owner//repo", valid: false},
		{name: "query", repo: "owner/repo?ref=main", valid: false},
		{name: "fragment", repo: "owner/repo#fragment", valid: false},
		{name: "encoded slash", repo: "owner/repo%2Fother", valid: false},
		{name: "space in owner", repo: "owner name/repo", valid: false},
		{name: "space in name", repo: "owner/repo name", valid: false},
		{name: "unicode", repo: "владелец/repo", valid: false},
		{name: "dot owner segment", repo: "./repo", valid: false},
		{name: "dot name segment", repo: "owner/.", valid: false},
		{name: "parent owner segment", repo: "../repo", valid: false},
		{name: "parent name segment", repo: "owner/..", valid: false},
		{name: "dot only", repo: ".", valid: false},
		{name: "parent only", repo: "..", valid: false},
		{name: "backslash", repo: `owner\\repo`, valid: false},
		{name: "semicolon", repo: "owner/repo;param", valid: false},
		{name: "colon", repo: "owner/repo:tag", valid: false},
		{name: "control character", repo: "owner/repo\n", valid: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateGithubRepo(tc.repo)
			if (err == nil) != tc.valid {
				t.Fatalf("validateGithubRepo(%q) error = %v, valid = %v", tc.repo, err, tc.valid)
			}
		})
	}
}

func TestResolveVersionWithConfigRejectsInvalidDisplayVersionAsClientValidation(t *testing.T) {
	_, err := (&GithubBuildConfigService{}).resolveVersionWithConfig(context.Background(), nil, "not-a-version", WorkflowExecutionIdentity{})
	if err == nil {
		t.Fatal("resolveVersionWithConfig() error = nil, want invalid display version error")
	}
	if !IsClientValidationError(err) {
		t.Fatalf("resolveVersionWithConfig() error = %T %v, want ClientValidationError", err, err)
	}
	if got, want := err.Error(), "invalid display version"; got != want {
		t.Fatalf("resolveVersionWithConfig() error = %q, want %q", got, want)
	}
}

func TestVersionCatalogRequiresExplicitWorkflowTagApprovalBeforeProvider(t *testing.T) {
	for _, test := range []struct {
		name        string
		ref         string
		approved    bool
		provider    bool
		approvalSHA string
	}{
		{name: "fresh empty selector"},
		{name: "retired rustqs branch", ref: legacyWorkflowExecutionRef},
		{name: "retired master branch", ref: "master", approved: true, provider: true, approvalSHA: strings.Repeat("a", 40)},
		{name: "retired full branch ref", ref: "refs/heads/" + legacyWorkflowExecutionRef, approved: true, provider: true, approvalSHA: strings.Repeat("a", 40)},
		{name: "tag without approval", ref: versionCatalogWorkflowRef},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := newVersionCatalogDB(t, "owner/repo")
			if err := db.Model(&model.GithubBuildConfig{}).Where("id = ?", 1).UpdateColumns(map[string]any{
				"branch":                         test.ref,
				"workflow_ref_approved":          test.approved,
				"workflow_ref_provider_verified": test.provider,
				"workflow_ref_approval_sha":      test.approvalSHA,
			}).Error; err != nil {
				t.Fatalf("set workflow selector state: %v", err)
			}
			saveVersionCatalogPAT(t)

			var requests int
			withGithubTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				return githubResponse(http.StatusInternalServerError, `{"message":"unexpected provider request"}`, nil), nil
			}))

			entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
			var approvalErr *WorkflowRefApprovalError
			if !errors.As(err, &approvalErr) || entries != nil || requests != 0 {
				t.Fatalf("GetAvailableVersions() = %#v, %v, requests=%d; want fail-closed approval error before provider access", entries, err, requests)
			}
			message := GithubSafeErrorMessage(err)
			for _, want := range []string{"Select and approve", "verified, protected workflow tag", "Legacy branch selectors"} {
				if !strings.Contains(message, want) {
					t.Fatalf("safe approval message %q does not include %q", message, want)
				}
			}
		})
	}
}

func TestVersionCatalogWithoutPATExplainsSetupBeforeApproval(t *testing.T) {
	db := newVersionCatalogDB(t, "owner/repo")
	if err := db.Model(&model.GithubBuildConfig{}).Where("id = ?", 1).UpdateColumns(map[string]any{
		"branch":                         "",
		"workflow_ref_approved":          false,
		"workflow_ref_provider_verified": false,
		"workflow_ref_approval_sha":      "",
	}).Error; err != nil {
		t.Fatalf("clear workflow approval: %v", err)
	}

	var requests int
	withGithubTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		return githubResponse(http.StatusInternalServerError, `{"message":"unexpected provider request"}`, nil), nil
	}))

	entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
	if err == nil || entries != nil || requests != 0 {
		t.Fatalf("GetAvailableVersions() = %#v, %v, requests=%d; want setup guidance before provider access", entries, err, requests)
	}
	var patErr *GithubBuildPATNotConfiguredError
	if !errors.As(err, &patErr) {
		t.Fatalf("GetAvailableVersions() error = %T %v, want missing-PAT setup state", err, err)
	}
	message := GithubSafeErrorMessage(err)
	const want = "Save the fine-grained PAT in GitHub Build settings, then select and explicitly approve a verified, protected workflow tag."
	if message != want {
		t.Fatalf("safe setup message = %q, want actionable PAT recovery guidance %q", message, want)
	}
	for _, forbidden := range []string{"github_pat_", "unexpected provider request", "api.github.com"} {
		if strings.Contains(message, forbidden) {
			t.Fatalf("safe setup message leaked %q: %q", forbidden, message)
		}
	}
}

func TestVersionCatalogDoesNotTreatMalformedRepositoryAsMissingPAT(t *testing.T) {
	db := newVersionCatalogDB(t, "owner/repo")
	if err := db.Model(&model.GithubBuildConfig{}).Where("id = ?", 1).Update("repo", "owner/repo/extra").Error; err != nil {
		t.Fatalf("set malformed repository: %v", err)
	}
	var requests int
	withGithubTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		return githubResponse(http.StatusInternalServerError, `{"message":"unexpected provider request"}`, nil), nil
	}))

	entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
	var patErr *GithubBuildPATNotConfiguredError
	var repositoryErr *GithubBuildRepositoryNotConfiguredError
	if err == nil || entries != nil || requests != 0 || errors.As(err, &patErr) || errors.As(err, &repositoryErr) {
		t.Fatalf("GetAvailableVersions() = %#v, %v, requests=%d; want distinct malformed-repository validation", entries, err, requests)
	}
	if !strings.Contains(err.Error(), "owner/name") {
		t.Fatalf("malformed-repository error = %q, want repository-shape validation", err)
	}
}

func TestVersionCatalogRejectsWorkflowTagMovedSinceApprovalBeforeReleaseLookup(t *testing.T) {
	for _, test := range []struct {
		name         string
		savePAT      bool
		wantPATError bool
	}{
		{name: "missing PAT", wantPATError: true},
		{name: "saved PAT", savePAT: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			newVersionCatalogDB(t, "owner/repo")
			if test.savePAT {
				saveVersionCatalogPAT(t)
			}
			const movedWorkflowSHA = "ffffffffffffffffffffffffffffffffffffffff"
			var releaseRequests int
			withGithubTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/git/ref/tags/workflow-v1"):
					return githubResponse(http.StatusOK, `{"ref":"`+versionCatalogWorkflowRef+`","object":{"sha":"`+versionCatalogWorkflowTagObjectSHA+`","type":"tag"}}`, nil), nil
				case strings.HasSuffix(req.URL.Path, "/git/tags/"+versionCatalogWorkflowTagObjectSHA):
					return githubResponse(http.StatusOK, `{"sha":"`+versionCatalogWorkflowTagObjectSHA+`","object":{"sha":"`+movedWorkflowSHA+`","type":"commit"},"verification":{"verified":true,"reason":"valid"}}`, nil), nil
				default:
					releaseRequests++
					return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
				}
			}))

			entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
			if test.wantPATError {
				var patErr *GithubBuildPATNotConfiguredError
				if !errors.As(err, &patErr) || entries != nil || releaseRequests != 0 {
					t.Fatalf("GetAvailableVersions() = %#v, %v, release requests=%d; want PAT setup before re-approval", entries, err, releaseRequests)
				}
				message := GithubSafeErrorMessage(err)
				const want = "Save the fine-grained PAT in GitHub Build settings, then select and explicitly approve a verified, protected workflow tag."
				if message != want {
					t.Fatalf("safe stale-approval message = %q, want actionable PAT recovery guidance %q", message, want)
				}
				return
			}
			var approvalErr *WorkflowRefApprovalError
			if !errors.As(err, &approvalErr) || entries != nil || releaseRequests != 0 {
				t.Fatalf("GetAvailableVersions() = %#v, %v, release requests=%d; want moved-tag rejection before catalog lookup", entries, err, releaseRequests)
			}
		})
	}
}

func TestVersionCatalogClassifiesLightweightAndMalformedWorkflowRefs(t *testing.T) {
	tagObjectSHA := strings.Repeat("b", 40)
	commitSHA := strings.Repeat("e", 40)
	lightweightRef := `{"ref":"` + versionCatalogWorkflowRef + `","object":{"sha":"` + commitSHA + `","type":"commit"}}`
	annotatedRef := `{"ref":"` + versionCatalogWorkflowRef + `","object":{"sha":"` + tagObjectSHA + `","type":"tag"}}`

	tests := []struct {
		name            string
		savePAT         bool
		refStatus       int
		refBody         string
		repositoryFound bool
		tagStatus       int
		tagBody         string
		transportError  bool
		wantPAT         bool
		wantApproval    bool
		wantContract    bool
		wantAPIStatus   int
		wantTransport   bool
	}{
		{name: "exact lightweight tag without PAT", refBody: lightweightRef, wantPAT: true},
		{name: "exact lightweight tag with PAT", savePAT: true, refBody: lightweightRef, wantApproval: true},
		{
			name:         "wrong ref with commit object is malformed",
			refBody:      `{"ref":"refs/tags/other","object":{"sha":"` + commitSHA + `","type":"commit"}}`,
			wantContract: true,
		},
		{
			name:         "unsupported object type is malformed",
			refBody:      `{"ref":"` + versionCatalogWorkflowRef + `","object":{"sha":"` + commitSHA + `","type":"tree"}}`,
			wantContract: true,
		},
		{
			name:         "invalid object hash is malformed",
			refBody:      `{"ref":"` + versionCatalogWorkflowRef + `","object":{"sha":"not-a-sha","type":"commit"}}`,
			wantContract: true,
		},
		{
			name:          "missing nested annotated object remains provider not-found",
			savePAT:       true,
			refBody:       annotatedRef,
			tagStatus:     http.StatusNotFound,
			wantAPIStatus: http.StatusNotFound,
		},
		{
			name:          "provider authorization failure remains distinct",
			savePAT:       true,
			refStatus:     http.StatusForbidden,
			refBody:       `{"message":"permission denied"}`,
			wantAPIStatus: http.StatusForbidden,
		},
		{
			name:           "workflow ref transport failure remains distinct",
			savePAT:        true,
			transportError: true,
			wantTransport:  true,
		},
		{
			name:            "unsupported tag after reachable repository requests approval",
			refStatus:       http.StatusNotFound,
			refBody:         `{"message":"tag not found"}`,
			repositoryFound: true,
			wantPAT:         true,
		},
		{
			name:         "well-formed unsigned tag requests reapproval",
			savePAT:      true,
			refBody:      annotatedRef,
			tagBody:      workflowTagObjectBody(tagObjectSHA, versionCatalogWorkflowSHA, false, "unsigned"),
			wantApproval: true,
		},
		{
			name:          "temporary signature verifier failure remains retryable",
			savePAT:       true,
			refBody:       annotatedRef,
			tagBody:       workflowTagObjectBody(tagObjectSHA, versionCatalogWorkflowSHA, false, "gpgverify_unavailable"),
			wantTransport: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			newVersionCatalogDB(t, "owner/repo")
			if test.savePAT {
				saveVersionCatalogPAT(t)
			}
			var releaseRequests int
			withGithubTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/repos/owner/repo/git/ref/tags/workflow-v1":
					if test.savePAT && req.Header.Get("Authorization") != "Bearer github_pat_catalog_test" {
						t.Errorf("workflow ref Authorization = %q, want saved PAT", req.Header.Get("Authorization"))
					}
					if !test.savePAT && req.Header.Get("Authorization") != "" {
						t.Errorf("workflow ref Authorization = %q, want anonymous request", req.Header.Get("Authorization"))
					}
					if test.transportError {
						return nil, errors.New("network unavailable")
					}
					status := test.refStatus
					if status == 0 {
						status = http.StatusOK
					}
					return githubResponse(status, test.refBody, nil), nil
				case "/repos/owner/repo/git/tags/" + tagObjectSHA:
					status := test.tagStatus
					if status == 0 {
						status = http.StatusOK
					}
					if test.tagBody != "" {
						return githubResponse(status, test.tagBody, nil), nil
					}
					return githubResponse(status, `{"message":"nested tag object unavailable"}`, nil), nil
				case "/repos/owner/repo":
					if !test.repositoryFound {
						t.Fatalf("unexpected repository reachability lookup")
					}
					return githubResponse(http.StatusOK, `{}`, nil), nil
				default:
					if strings.Contains(req.URL.Path, "/releases") {
						releaseRequests++
					}
					t.Fatalf("unexpected workflow catalog request: %s %s", req.Method, req.URL.RequestURI())
					return nil, nil
				}
			}))

			entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
			if entries != nil || err == nil || releaseRequests != 0 {
				t.Fatalf("GetAvailableVersions() = %#v, %v, release requests=%d; want classification before release lookup", entries, err, releaseRequests)
			}
			switch {
			case test.wantPAT:
				var patErr *GithubBuildPATNotConfiguredError
				if !errors.As(err, &patErr) {
					t.Fatalf("GetAvailableVersions() error = %T %v, want PAT-first setup", err, err)
				}
				if message := GithubSafeErrorMessage(err); !strings.Contains(message, "Save the fine-grained PAT") {
					t.Fatalf("safe message = %q, want PAT-first recovery", message)
				}
			case test.wantApproval:
				var approvalErr *WorkflowRefApprovalError
				if !errors.As(err, &approvalErr) {
					t.Fatalf("GetAvailableVersions() error = %T %v, want explicit approval guidance", err, err)
				}
				if message := GithubSafeErrorMessage(err); !strings.Contains(message, "Select and approve") {
					t.Fatalf("safe message = %q, want explicit approval guidance", message)
				}
			case test.wantContract:
				var contractErr *GithubContractError
				var approvalErr *WorkflowRefApprovalError
				var patErr *GithubBuildPATNotConfiguredError
				if !errors.As(err, &contractErr) || errors.As(err, &approvalErr) || errors.As(err, &patErr) {
					t.Fatalf("GetAvailableVersions() error = %T %v, want malformed-response classification", err, err)
				}
			case test.wantTransport:
				var transportErr *GithubTransportError
				if !errors.As(err, &transportErr) || !IsGithubRetryable(err) || IsGithubTerminal(err) {
					t.Fatalf("GetAvailableVersions() error = %T %v, want retryable verifier failure", err, err)
				}
				if got := GithubSafeErrorMessage(err); got != "GitHub provider is unavailable" {
					t.Fatalf("safe verifier message = %q, want provider-unavailable recovery", got)
				}
			case test.wantAPIStatus != 0:
				var apiErr *GithubAPIError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != test.wantAPIStatus {
					t.Fatalf("GetAvailableVersions() error = %T %v, want GithubAPIError %d", err, err, test.wantAPIStatus)
				}
			case test.wantTransport:
				var transportErr *GithubTransportError
				if !errors.As(err, &transportErr) {
					t.Fatalf("GetAvailableVersions() error = %T %v, want transport classification", err, err)
				}
			default:
				t.Fatalf("test %q has no expected classification", test.name)
			}
		})
	}
}

func TestVersionCatalogFollowsPaginationAndResolvesConfiguredRepo(t *testing.T) {
	newVersionCatalogDB(t, "owner/repo-a")
	sha := strings.Repeat("a", 40)
	var pathsMu sync.Mutex
	var paths []string
	withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		pathsMu.Lock()
		paths = append(paths, req.URL.RequestURI())
		pathsMu.Unlock()
		switch {
		case req.URL.Path == "/repos/owner/repo-a/releases" && req.URL.Query().Get("page") == "":
			return githubResponse(http.StatusOK, `[{"id":7,"tag_name":"offline-assets-1.4.7"},{"id":8,"tag_name":"not-an-assets-release"}]`, http.Header{
				"Link": []string{`<https://api.github.com/repos/owner/repo-a/releases?per_page=100&page=2>; rel="next"`},
			}), nil
		case req.URL.Path == "/repos/owner/repo-a/releases" && req.URL.Query().Get("page") == "2":
			return githubResponse(http.StatusOK, `[{"id":9,"tag_name":"offline-assets-1.4.8"},{"id":10,"tag_name":"offline-assets-not-semver"}]`, nil), nil
		case req.URL.Path == "/repos/owner/repo-a/releases/7":
			return githubResponse(http.StatusOK, testReleaseDetails(7, "offline-assets-1.4.7"), nil), nil
		case req.URL.Path == "/repos/owner/repo-a/releases/9":
			return githubResponse(http.StatusOK, testReleaseDetails(9, "offline-assets-1.4.8"), nil), nil
		case strings.HasPrefix(req.URL.Path, "/repos/owner/repo-a/git/ref/tags/"):
			version := strings.TrimPrefix(req.URL.Path, "/repos/owner/repo-a/git/ref/tags/")
			return githubResponse(http.StatusOK, `{"ref":"refs/tags/`+version+`","object":{"sha":"`+sha+`","type":"commit"}}`, nil), nil
		default:
			return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
		}
	}))

	entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
	if err != nil {
		t.Fatalf("GetAvailableVersions() error = %v", err)
	}
	if len(entries) != 2 || entries[0].DisplayVersion != "1.4.8" || entries[1].DisplayVersion != "1.4.7" {
		t.Fatalf("catalog entries = %#v, want semver-descending 1.4.8 and 1.4.7", entries)
	}
	identity, err := (&GithubBuildConfigService{}).resolveVersionWithConfig(context.Background(),
		&model.GithubBuildConfig{Repo: "owner/repo-a"}, "1.4.8",
		WorkflowExecutionIdentity{Ref: entries[0].WorkflowRef, SHA: entries[0].WorkflowSHA})
	if err != nil {
		t.Fatalf("resolveVersionWithConfig() error = %v", err)
	}
	if identity.Repo != "owner/repo-a" || identity.BuildRef != sha || identity.SourceTag != "1.4.8" || identity.WorkflowRef != versionCatalogWorkflowRef || identity.WorkflowSHA != versionCatalogWorkflowSHA || identity.AssetsRelease.ID != 9 || len(identity.AssetsRelease.Assets) != len(requiredOfflineAssetNames) {
		t.Fatalf("resolved identity = %#v", identity)
	}
	pathsMu.Lock()
	defer pathsMu.Unlock()
	for _, path := range paths {
		if !strings.Contains(path, "/repos/owner/repo-a/") {
			t.Errorf("catalog request escaped configured repo: %q", path)
		}
	}
}

func TestVersionCatalogCacheInvalidatesWhenConfiguredRepoChanges(t *testing.T) {
	db := newVersionCatalogDB(t, "owner/repo-a")
	sha := strings.Repeat("b", 40)
	var releaseRequests int32
	withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/releases") {
			atomic.AddInt32(&releaseRequests, 1)
			return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.8"}]`, nil), nil
		}
		if req.URL.Path == "/repos/owner/repo-a/releases/1" || req.URL.Path == "/repos/owner/repo-b/releases/1" {
			return githubResponse(http.StatusOK, testReleaseDetails(1, "offline-assets-1.4.8"), nil), nil
		}
		if strings.HasPrefix(req.URL.Path, "/repos/owner/repo-a/git/ref/tags/") || strings.HasPrefix(req.URL.Path, "/repos/owner/repo-b/git/ref/tags/") {
			return githubResponse(http.StatusOK, `{"ref":"refs/tags/1.4.8","object":{"sha":"`+sha+`","type":"commit"}}`, nil), nil
		}
		return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
	}))

	if _, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background()); err != nil {
		t.Fatalf("first catalog call: %v", err)
	}
	if err := db.Model(&model.GithubBuildConfig{}).Where("id = ?", 1).Update("repo", "owner/repo-b").Error; err != nil {
		t.Fatalf("mutate configured repo: %v", err)
	}
	entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
	if err != nil {
		t.Fatalf("catalog call after repo mutation: %v", err)
	}
	if len(entries) != 1 || entries[0].Repo != "owner/repo-b" {
		t.Fatalf("catalog after repo mutation = %#v", entries)
	}
	if got := atomic.LoadInt32(&releaseRequests); got != 2 {
		t.Fatalf("release requests = %d, want one request per configured repo", got)
	}
}

func TestVersionCatalogSkipsUnverifiableSourceTagButKeepsValidVersions(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		code int
	}{
		{name: "missing source tag", code: http.StatusNotFound, body: `{"message":"missing"}`},
		{name: "mismatched source ref", code: http.StatusOK, body: `{"ref":"refs/tags/1.4.8","object":{"sha":"` + strings.Repeat("c", 40) + `","type":"commit"}}`},
		{name: "non-commit source object", code: http.StatusOK, body: `{"ref":"refs/tags/1.4.7","object":{"sha":"` + strings.Repeat("c", 40) + `","type":"tag"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			newVersionCatalogDB(t, "owner/repo")
			withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/releases"):
					return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.7"},{"id":2,"tag_name":"offline-assets-1.4.8"}]`, nil), nil
				case req.URL.Path == "/repos/owner/repo/releases/1":
					return githubResponse(http.StatusOK, testReleaseDetails(1, "offline-assets-1.4.7"), nil), nil
				case req.URL.Path == "/repos/owner/repo/releases/2":
					return githubResponse(http.StatusOK, testReleaseDetails(2, "offline-assets-1.4.8"), nil), nil
				case req.URL.Path == "/repos/owner/repo/git/ref/tags/1.4.7":
					return githubResponse(test.code, test.body, nil), nil
				case req.URL.Path == "/repos/owner/repo/git/ref/tags/1.4.8":
					return githubResponse(http.StatusOK, `{"ref":"refs/tags/1.4.8","object":{"sha":"`+strings.Repeat("a", 40)+`","type":"commit"}}`, nil), nil
				default:
					return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
				}
			}))
			entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
			if err != nil {
				t.Fatalf("GetAvailableVersions() error = %v, want valid release retained", err)
			}
			if len(entries) != 1 || entries[0].DisplayVersion != "1.4.8" {
				t.Fatalf("catalog entries = %#v, want only fully verified 1.4.8", entries)
			}
			// A skipped release must stay unselectable even though the catalog
			// itself succeeded for another version.
			_, err = (&GithubBuildConfigService{}).resolveVersionWithConfig(context.Background(),
				&model.GithubBuildConfig{Repo: "owner/repo"}, "1.4.7",
				WorkflowExecutionIdentity{Ref: versionCatalogWorkflowRef, SHA: versionCatalogWorkflowSHA})
			var validationErr *ClientValidationError
			if !errors.As(err, &validationErr) {
				t.Fatalf("resolveVersionWithConfig(skipped) error = %T %v, want fail-closed client validation", err, err)
			}
		})
	}
}

func TestVersionCatalogLogsSkippedReleaseDiagnosticsWithoutProviderData(t *testing.T) {
	var output strings.Builder
	previousLogger := Logger
	Logger = slog.New(slog.NewTextHandler(&output, nil))
	t.Cleanup(func() { Logger = previousLogger })

	newVersionCatalogDB(t, "owner/repo")
	withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/releases"):
			return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.7"},{"id":2,"tag_name":"offline-assets-1.4.8"}]`, nil), nil
		case req.URL.Path == "/repos/owner/repo/releases/1":
			return githubResponse(http.StatusOK, testReleaseDetails(1, "offline-assets-1.4.7"), nil), nil
		case req.URL.Path == "/repos/owner/repo/releases/2":
			return githubResponse(http.StatusOK, testReleaseDetails(2, "offline-assets-1.4.8"), nil), nil
		case req.URL.Path == "/repos/owner/repo/git/ref/tags/1.4.7":
			return githubResponse(http.StatusNotFound, `{"message":"private provider detail github_pat_secret"}`, nil), nil
		case req.URL.Path == "/repos/owner/repo/git/ref/tags/1.4.8":
			return githubResponse(http.StatusOK, `{"ref":"refs/tags/1.4.8","object":{"sha":"`+strings.Repeat("a", 40)+`","type":"commit"}}`, nil), nil
		default:
			return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
		}
	}))
	entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
	if err != nil || len(entries) != 1 || entries[0].DisplayVersion != "1.4.8" {
		t.Fatalf("GetAvailableVersions() = %#v, %v; want the verified release retained", entries, err)
	}
	logged := output.String()
	for _, want := range []string{"release skipped", "1.4.7", "status=404"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("skipped-release log = %q, want %q", logged, want)
		}
	}
	for _, forbidden := range []string{"private provider detail", "github_pat_secret", "api.github.com"} {
		if strings.Contains(logged, forbidden) {
			t.Fatalf("skipped-release log leaked %q: %q", forbidden, logged)
		}
	}
}

func TestVersionCatalogSkipsReleaseDeletedAfterListing(t *testing.T) {
	newVersionCatalogDB(t, "owner/repo")
	withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/releases"):
			return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.7"},{"id":2,"tag_name":"offline-assets-1.4.8"}]`, nil), nil
		case req.URL.Path == "/repos/owner/repo/releases/1":
			return githubResponse(http.StatusNotFound, `{"message":"release deleted"}`, nil), nil
		case req.URL.Path == "/repos/owner/repo/releases/2":
			return githubResponse(http.StatusOK, testReleaseDetails(2, "offline-assets-1.4.8"), nil), nil
		case req.URL.Path == "/repos/owner/repo/git/ref/tags/1.4.8":
			return githubResponse(http.StatusOK, `{"ref":"refs/tags/1.4.8","object":{"sha":"`+strings.Repeat("a", 40)+`","type":"commit"}}`, nil), nil
		default:
			return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
		}
	}))
	entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
	if err != nil {
		t.Fatalf("GetAvailableVersions() error = %v, want remaining verified release", err)
	}
	if len(entries) != 1 || entries[0].DisplayVersion != "1.4.8" {
		t.Fatalf("catalog entries = %#v, want only 1.4.8", entries)
	}
}

func TestVersionCatalogKeepsProviderFailuresVisible(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
	}{
		{name: "unauthorized", status: http.StatusUnauthorized},
		{name: "forbidden", status: http.StatusForbidden},
		{name: "rate limited", status: http.StatusTooManyRequests},
		{name: "provider outage", status: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			newVersionCatalogDB(t, "owner/repo")
			saveVersionCatalogPAT(t)
			withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if got := req.Header.Get("Authorization"); got != "Bearer github_pat_catalog_test" {
					t.Errorf("provider Authorization = %q, want the saved PAT on provider-backed lookup", got)
				}
				switch {
				case strings.HasSuffix(req.URL.Path, "/releases"):
					return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.7"},{"id":2,"tag_name":"offline-assets-1.4.8"}]`, nil), nil
				case req.URL.Path == "/repos/owner/repo/releases/1":
					return githubResponse(http.StatusOK, testReleaseDetails(1, "offline-assets-1.4.7"), nil), nil
				case req.URL.Path == "/repos/owner/repo/releases/2":
					return githubResponse(http.StatusOK, testReleaseDetails(2, "offline-assets-1.4.8"), nil), nil
				case req.URL.Path == "/repos/owner/repo/git/ref/tags/1.4.7":
					return githubResponse(test.status, `{"message":"bounded failure"}`, nil), nil
				case req.URL.Path == "/repos/owner/repo/git/ref/tags/1.4.8":
					return githubResponse(http.StatusOK, `{"ref":"refs/tags/1.4.8","object":{"sha":"`+strings.Repeat("a", 40)+`","type":"commit"}}`, nil), nil
				default:
					return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
				}
			}))
			entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
			if err == nil || entries != nil {
				t.Fatalf("GetAvailableVersions() = %#v, %v; want no partial catalog on provider failure", entries, err)
			}
			var apiErr *GithubAPIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != test.status {
				t.Fatalf("GetAvailableVersions() error = %T %v, want GithubAPIError %d", err, err, test.status)
			}
			var patErr *GithubBuildPATNotConfiguredError
			if errors.As(err, &patErr) {
				t.Fatalf("provider rejection was misclassified as missing PAT: %T %v", err, err)
			}
		})
	}
	t.Run("transport failure", func(t *testing.T) {
		newVersionCatalogDB(t, "owner/repo")
		saveVersionCatalogPAT(t)
		withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(req.URL.Path, "/releases"):
				return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.7"}]`, nil), nil
			case req.URL.Path == "/repos/owner/repo/releases/1":
				return githubResponse(http.StatusOK, testReleaseDetails(1, "offline-assets-1.4.7"), nil), nil
			case req.URL.Path == "/repos/owner/repo/git/ref/tags/1.4.7":
				return nil, errors.New("network unavailable")
			default:
				return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
			}
		}))
		_, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
		var transportErr *GithubTransportError
		if !errors.As(err, &transportErr) {
			t.Fatalf("GetAvailableVersions() error = %T %v, want visible transport failure", err, err)
		}
	})
}

func TestVersionCatalogFailsInsteadOfReturningEmptyCatalog(t *testing.T) {
	newVersionCatalogDB(t, "owner/repo")
	withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/releases"):
			return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.8"}]`, nil), nil
		case req.URL.Path == "/repos/owner/repo/releases/1":
			return githubResponse(http.StatusOK, testReleaseDetails(1, "offline-assets-1.4.8"), nil), nil
		default:
			return githubResponse(http.StatusNotFound, `{"message":"missing source tag"}`, nil), nil
		}
	}))
	entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
	if err == nil || entries != nil {
		t.Fatalf("GetAvailableVersions() = %#v, %v; want an error when no release is verifiable", entries, err)
	}
	// The total failure keeps the per-release typed cause instead of
	// collapsing to a plain message.
	var catalogErr *versionCatalogError
	if !errors.As(err, &catalogErr) || len(catalogErr.failures) != 1 || catalogErr.failures[0].version != "1.4.8" {
		t.Fatalf("GetAvailableVersions() error = %T %v, want one release-scoped catalog failure", err, err)
	}
	if got, want := GithubSafeErrorMessage(err), "no offline-assets release passed verification"; got != want {
		t.Fatalf("GithubSafeErrorMessage() = %q, want %q", got, want)
	}
	detail := GithubErrorDetail(err)
	for _, want := range []string{"release 1.4.8", "status=404", "terminal=true"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("GithubErrorDetail() = %q, want %q", detail, want)
		}
	}
	if strings.Contains(detail, "missing source tag") || strings.Contains(detail, "api.github.com") {
		t.Fatalf("GithubErrorDetail() leaked provider data: %q", detail)
	}
}

func TestVersionCatalogDistinguishesMissingAssetsReleasesFromFailedCandidates(t *testing.T) {
	newVersionCatalogDB(t, "owner/repo")
	withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/releases"):
			return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"not-an-assets-release"}]`, nil), nil
		default:
			return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
		}
	}))
	entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
	if err == nil || entries != nil {
		t.Fatalf("GetAvailableVersions() = %#v, %v; want an error without offline-assets releases", entries, err)
	}
	var catalogErr *versionCatalogError
	if !errors.As(err, &catalogErr) || len(catalogErr.failures) != 0 {
		t.Fatalf("GetAvailableVersions() error = %T %v, want an empty catalog error", err, err)
	}
	if got, want := GithubSafeErrorMessage(err), "configured repository has no usable offline-assets releases"; got != want {
		t.Fatalf("GithubSafeErrorMessage() = %q, want %q", got, want)
	}
}

func TestVersionCatalogSkipsInvalidReleaseAssetsButKeepsValidVersions(t *testing.T) {
	for _, test := range []struct {
		name       string
		mutateBody func(string) string
	}{
		{name: "missing asset", mutateBody: func(body string) string {
			return strings.Replace(body, `{"id":104,"name":"printer_driver_adapter.zip","digest":"sha256:`+strings.Repeat("4", 64)+`"}`, "", 1)
		}},
		{name: "missing digest", mutateBody: func(body string) string {
			return strings.Replace(body, "sha256:"+strings.Repeat("1", 64), "", 1)
		}},
		{name: "provider supplied non-sha256 digest", mutateBody: func(body string) string {
			return strings.Replace(body, "sha256:"+strings.Repeat("1", 64), "md5:"+strings.Repeat("1", 32), 1)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			newVersionCatalogDB(t, "owner/repo")
			withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/releases"):
					return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.7"},{"id":2,"tag_name":"offline-assets-1.4.8"}]`, nil), nil
				case req.URL.Path == "/repos/owner/repo/releases/1":
					return githubResponse(http.StatusOK, test.mutateBody(testReleaseDetails(1, "offline-assets-1.4.7")), nil), nil
				case req.URL.Path == "/repos/owner/repo/releases/2":
					return githubResponse(http.StatusOK, testReleaseDetails(2, "offline-assets-1.4.8"), nil), nil
				case strings.HasPrefix(req.URL.Path, "/repos/owner/repo/git/ref/tags/"):
					version := strings.TrimPrefix(req.URL.Path, "/repos/owner/repo/git/ref/tags/")
					return githubResponse(http.StatusOK, `{"ref":"refs/tags/`+version+`","object":{"sha":"`+strings.Repeat("a", 40)+`","type":"commit"}}`, nil), nil
				default:
					return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
				}
			}))
			entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
			if err != nil {
				t.Fatalf("GetAvailableVersions() error = %v, want valid release retained", err)
			}
			if len(entries) != 1 || entries[0].DisplayVersion != "1.4.8" {
				t.Fatalf("catalog entries = %#v, want only fully verified 1.4.8", entries)
			}
		})
	}
}

func TestVersionCatalogConcurrentCallsShareOneRefresh(t *testing.T) {
	newVersionCatalogDB(t, "owner/repo")
	sha := strings.Repeat("d", 40)
	var releases, refs int32
	withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/releases"):
			atomic.AddInt32(&releases, 1)
			time.Sleep(20 * time.Millisecond)
			return githubResponse(http.StatusOK, `[{"id":1,"tag_name":"offline-assets-1.4.8"}]`, nil), nil
		case strings.Contains(req.URL.Path, "/git/ref/tags/"):
			atomic.AddInt32(&refs, 1)
			return githubResponse(http.StatusOK, `{"ref":"refs/tags/1.4.8","object":{"sha":"`+sha+`","type":"commit"}}`, nil), nil
		case req.URL.Path == "/repos/owner/repo/releases/1":
			return githubResponse(http.StatusOK, testReleaseDetails(1, "offline-assets-1.4.8"), nil), nil
		default:
			return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
		}
	}))

	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			entries, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
			if err == nil && len(entries) != 1 {
				err = errors.New("unexpected catalog length")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent catalog call: %v", err)
		}
	}
	if atomic.LoadInt32(&releases) != 1 || atomic.LoadInt32(&refs) != 1 {
		t.Fatalf("refresh requests = releases:%d refs:%d, want one each", releases, refs)
	}
}

func TestVersionCatalogResolvesReleasesWithBoundedConcurrency(t *testing.T) {
	newVersionCatalogDB(t, "owner/repo")
	const releaseCount = maxCatalogReleaseConcurrency * 2
	sha := strings.Repeat("a", 40)

	blocked := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(blocked) }) }
	t.Cleanup(releaseAll)
	windowFilled := make(chan struct{})
	var windowOnce sync.Once
	var inFlight, maxInFlight int32

	withVersionCatalogTransport(t, githubRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/releases"):
			records := make([]string, 0, releaseCount)
			for id := 1; id <= releaseCount; id++ {
				records = append(records, fmt.Sprintf(`{"id":%d,"tag_name":"offline-assets-1.4.%d"}`, id, id))
			}
			return githubResponse(http.StatusOK, "["+strings.Join(records, ",")+"]", nil), nil
		case strings.Contains(req.URL.Path, "/releases/"):
			id := strings.TrimPrefix(req.URL.Path, "/repos/owner/repo/releases/")
			current := atomic.AddInt32(&inFlight, 1)
			for {
				max := atomic.LoadInt32(&maxInFlight)
				if current <= max || atomic.CompareAndSwapInt32(&maxInFlight, max, current) {
					break
				}
			}
			if current == int32(maxCatalogReleaseConcurrency) {
				windowOnce.Do(func() { close(windowFilled) })
			}
			<-blocked
			atomic.AddInt32(&inFlight, -1)
			idNumber, err := strconv.ParseInt(id, 10, 64)
			if err != nil {
				return nil, err
			}
			return githubResponse(http.StatusOK, testReleaseDetails(idNumber, "offline-assets-1.4."+id), nil), nil
		case strings.HasPrefix(req.URL.Path, "/repos/owner/repo/git/ref/tags/"):
			version := strings.TrimPrefix(req.URL.Path, "/repos/owner/repo/git/ref/tags/")
			return githubResponse(http.StatusOK, `{"ref":"refs/tags/`+version+`","object":{"sha":"`+sha+`","type":"commit"}}`, nil), nil
		default:
			return githubResponse(http.StatusNotFound, `{"message":"unexpected endpoint"}`, nil), nil
		}
	}))

	done := make(chan error, 1)
	go func() {
		_, err := (&GithubBuildConfigService{}).GetAvailableVersions(context.Background())
		done <- err
	}()
	windowObserved := true
	select {
	case <-windowFilled:
	case <-time.After(5 * time.Second):
		windowObserved = false
	}
	releaseAll()
	if err := <-done; err != nil {
		t.Fatalf("GetAvailableVersions() error = %v", err)
	}
	if !windowObserved {
		t.Fatal("catalog did not fill the bounded concurrency window; release resolution is still sequential")
	}
	if got := atomic.LoadInt32(&maxInFlight); got != int32(maxCatalogReleaseConcurrency) {
		t.Fatalf("max concurrent release resolutions = %d, want the bounded window %d", got, maxCatalogReleaseConcurrency)
	}
}

func newVersionCatalogDB(t *testing.T, repo string) *gorm.DB {
	t.Helper()
	t.Setenv("SECRET_ENCRYPTION_KEY", "focused-test-at-rest-key")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.GithubBuildConfig{}); err != nil {
		t.Fatalf("migrate GitHub config: %v", err)
	}
	if err := db.Create(&model.GithubBuildConfig{
		IdModel:                     model.IdModel{Id: 1},
		Repo:                        repo,
		Branch:                      versionCatalogWorkflowRef,
		WorkflowRefApproved:         true,
		WorkflowRefProviderVerified: true,
		WorkflowRefApprovalSHA:      versionCatalogWorkflowSHA,
	}).Error; err != nil {
		t.Fatalf("create GitHub config: %v", err)
	}
	previousDB := DB
	DB = db
	resetVersionCatalogCache()
	t.Cleanup(func() {
		resetVersionCatalogCache()
		DB = previousDB
		_ = sqlDB.Close()
	})
	return db
}

func saveVersionCatalogPAT(t *testing.T) {
	t.Helper()
	config, err := (&GithubBuildConfigService{}).Get()
	if err != nil {
		t.Fatalf("load GitHub build config: %v", err)
	}
	config.Token = "github_pat_catalog_test"
	if err := (&GithubBuildConfigService{}).Save(config); err != nil {
		t.Fatalf("save test GitHub PAT: %v", err)
	}
}
