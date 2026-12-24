package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// validManifest is a published manifest of one stable release.
const validManifest = `{
  "manifest_version": 1,
  "generated_at": "2026-12-22T10:00:00Z",
  "release": {
    "tag": "v1.2.3",
    "version": "1.2.3",
    "commit": "0123456789abcdef0123456789abcdef01234567",
    "channel": "stable",
    "release_notes_url": "https://github.com/bashrusakh/DeskForge/releases/tag/v1.2.3",
    "manifest_url": "https://github.com/bashrusakh/DeskForge/releases/download/v1.2.3/release-manifest.json"
  },
  "image": {
    "repository": "ghcr.io/bashrusakh/deskforge",
    "tag": "1.2.3",
    "digest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  },
  "database": {
    "schema_version": 310,
    "irreversible_migrations": [
      {"version": 309, "summary": "users.is_admin is dropped after users.role is populated."}
    ]
  },
  "env_schema": [
    {"name": "TZ", "description": "Timezone", "scope": "HBBS", "sensitivity": "non-secret", "example": "UTC", "active": true}
  ],
  "compose": {"compose.yaml": "sha256:abc"},
  "advisories": []
}`

func TestParseReleaseManifestReadsThePublishedContract(t *testing.T) {
	manifest, err := ParseReleaseManifest([]byte(validManifest))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Release.Tag != "v1.2.3" || manifest.Release.Version != "1.2.3" {
		t.Fatalf("release = %+v", manifest.Release)
	}
	if manifest.Database.SchemaVersion != 310 {
		t.Fatalf("schema version = %d, want 310", manifest.Database.SchemaVersion)
	}
	if len(manifest.Database.IrreversibleMigrations) != 1 ||
		manifest.Database.IrreversibleMigrations[0].Version != 309 {
		t.Fatalf("irreversible migrations = %+v", manifest.Database.IrreversibleMigrations)
	}
	if manifest.Image == nil || manifest.Image.Digest == "" {
		t.Fatalf("image = %+v", manifest.Image)
	}
}

func TestParseReleaseManifestRefusesAnUnknownContract(t *testing.T) {
	if _, err := ParseReleaseManifest([]byte(strings.Replace(validManifest, `"manifest_version": 1`, `"manifest_version": 2`, 1))); err == nil {
		t.Fatal("an unknown manifest version was accepted")
	}
	if _, err := ParseReleaseManifest([]byte(strings.Replace(validManifest, `"tag": "v1.2.3",`, `"tag": "",`, 1))); err == nil {
		t.Fatal("a manifest without a release tag was accepted")
	}
	if _, err := ParseReleaseManifest([]byte("not json")); err == nil {
		t.Fatal("a malformed manifest was accepted")
	}
}

// The update check compares the published release with the running build.
func TestCheckReleaseUpdateReportsTheAvailableRelease(t *testing.T) {
	fetcher := func(context.Context, string) ([]byte, error) { return []byte(validManifest), nil }
	result, err := CheckReleaseUpdate(context.Background(), fetcher, UpdateIdentity{Version: "v1.0.0", Commit: "aaaa"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != UpdateCheckAvailable || !result.Available {
		t.Fatalf("result = %+v, want an available update", result)
	}
	if result.Latest == nil || result.Latest.Version != "1.2.3" {
		t.Fatalf("latest = %+v", result.Latest)
	}
	if result.ReleaseNotesURL != "https://github.com/bashrusakh/DeskForge/releases/tag/v1.2.3" {
		t.Fatalf("release notes url = %q", result.ReleaseNotesURL)
	}
	if result.SchemaVersion != 310 {
		t.Fatalf("schema version = %d, want 310", result.SchemaVersion)
	}
}

// The same release is not an update.
func TestCheckReleaseUpdateReportsAnUpToDateServer(t *testing.T) {
	fetcher := func(context.Context, string) ([]byte, error) { return []byte(validManifest), nil }
	result, err := CheckReleaseUpdate(context.Background(), fetcher, UpdateIdentity{
		Version: "v1.2.3",
		Commit:  "0123456789abcdef0123456789abcdef01234567",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != UpdateCheckUpToDate || result.Available {
		t.Fatalf("result = %+v, want an up-to-date server", result)
	}
}

// A beta build already contains the stable release of the same version, so
// it is never told to move to it.
func TestCheckReleaseUpdateDoesNotDowngradeABetaBuild(t *testing.T) {
	fetcher := func(context.Context, string) ([]byte, error) { return []byte(validManifest), nil }
	result, err := CheckReleaseUpdate(context.Background(), fetcher, UpdateIdentity{
		Version: "v1.2.3",
		Commit:  "9999999999999999999999999999999999999999",
		Beta:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Available {
		t.Fatalf("result = %+v, want no update for a beta build", result)
	}
}

// An unreachable manifest is an unavailable check, never an error.
func TestCheckReleaseUpdateReportsAnUnavailableManifest(t *testing.T) {
	fetcher := func(context.Context, string) ([]byte, error) {
		return nil, errors.New("dial tcp: network is unreachable")
	}
	result, err := CheckReleaseUpdate(context.Background(), fetcher, UpdateIdentity{Version: "v1.0.0"})
	if err != nil {
		t.Fatalf("an unreachable manifest must not fail the check: %v", err)
	}
	if result.Status != UpdateCheckUnavailable || result.Available {
		t.Fatalf("result = %+v, want an unavailable check", result)
	}
	if result.Message == "" {
		t.Fatal("an unavailable check must explain itself")
	}
}

// A manifest that cannot be read is an unavailable check too.
func TestCheckReleaseUpdateReportsAnUnreadableManifest(t *testing.T) {
	fetcher := func(context.Context, string) ([]byte, error) { return []byte("not json"), nil }
	result, err := CheckReleaseUpdate(context.Background(), fetcher, UpdateIdentity{Version: "v1.0.0"})
	if err != nil {
		t.Fatalf("an unreadable manifest must not fail the check: %v", err)
	}
	if result.Status != UpdateCheckUnavailable {
		t.Fatalf("status = %q, want %q", result.Status, UpdateCheckUnavailable)
	}
}

// The check needs a manifest source; without one it never reaches out.
func TestCheckReleaseUpdateRequiresAFetcher(t *testing.T) {
	if _, err := CheckReleaseUpdate(context.Background(), nil, UpdateIdentity{}); err == nil {
		t.Fatal("the update check ran without a manifest fetcher")
	}
}

// The production fetcher only reaches the allowlisted hosts, so an
// operator-supplied URL cannot turn the check into a request against an
// internal service.
func TestReleaseManifestFetcherRejectsForeignHosts(t *testing.T) {
	fetcher := NewReleaseManifestFetcher()
	for _, rawURL := range []string{
		"https://internal.example.com/release-manifest.json",
		"http://github.com/bashrusakh/DeskForge/releases/latest/download/release-manifest.json",
		"https://github.com.evil.example/release-manifest.json",
	} {
		if _, err := fetcher(context.Background(), rawURL); err == nil {
			t.Fatalf("the fetcher accepted %s", rawURL)
		}
	}
}

// redirectTransport serves a recorded redirect chain: each allowlisted host
// answers with the next location, and the asset host answers with the body.
type redirectTransport struct {
	requests []string
	chain    map[string]string
}

func (t *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests = append(t.requests, req.URL.String())
	target, ok := t.chain[req.URL.Hostname()]
	if !ok {
		return nil, fmt.Errorf("unexpected request to %s", req.URL)
	}
	if target == "" {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(validManifest)),
			Request:    req,
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     http.Header{"Location": []string{target}},
		Body:       http.NoBody,
		Request:    req,
	}, nil
}

// A real GitHub release asset redirects from github.com to the GitHub
// release-asset host. The fetcher follows that recorded chain and reads the
// manifest.
func TestReleaseManifestFetcherFollowsTheGitHubAssetChain(t *testing.T) {
	transport := &redirectTransport{chain: map[string]string{
		"github.com":                           "https://release-assets.githubusercontent.com/github-production-release-asset/1/2?sp=r",
		"release-assets.githubusercontent.com": "",
	}}
	client := releaseManifestClient()
	client.Transport = transport
	body, err := newReleaseManifestFetcher(client)(context.Background(), ReleaseManifestURL)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != validManifest {
		t.Fatalf("body = %q, want the manifest", body)
	}
	if len(transport.requests) != 2 {
		t.Fatalf("requests = %v, want the github.com request and the asset request", transport.requests)
	}
}

// A redirect to a host that is not GitHub-owned is still refused.
func TestReleaseManifestFetcherRejectsAForeignRedirect(t *testing.T) {
	transport := &redirectTransport{chain: map[string]string{
		"github.com": "https://release-assets.example.com/asset",
	}}
	client := releaseManifestClient()
	client.Transport = transport
	if _, err := newReleaseManifestFetcher(client)(context.Background(), ReleaseManifestURL); err == nil {
		t.Fatal("the fetcher followed a redirect to a foreign host")
	}
}

// Availability depends only on the version ordering. The image reports a
// short commit while the manifest carries the full one, and a rebuilt or
// reordered release of the same version is not newer.
func TestReleaseUpdateAvailabilityDependsOnlyOnTheVersion(t *testing.T) {
	cases := []struct {
		name      string
		current   UpdateIdentity
		published UpdateIdentity
		want      bool
	}{
		{"newer published", UpdateIdentity{Version: "1.2.3", Commit: "abcdef0"}, UpdateIdentity{Version: "1.2.4", Commit: "0123456789abcdef0123456789abcdef01234567"}, true},
		{"same version short and full commit", UpdateIdentity{Version: "1.2.3", Commit: "0123456"}, UpdateIdentity{Version: "1.2.3", Commit: "0123456789abcdef0123456789abcdef01234567"}, false},
		{"same version different commit", UpdateIdentity{Version: "1.2.3", Commit: "aaaaaaa"}, UpdateIdentity{Version: "1.2.3", Commit: "bbbbbbb"}, false},
		{"older published", UpdateIdentity{Version: "1.2.3"}, UpdateIdentity{Version: "1.2.2"}, false},
		{"beta same version", UpdateIdentity{Version: "1.2.3", Beta: true}, UpdateIdentity{Version: "1.2.3"}, false},
		{"unparseable running", UpdateIdentity{Version: "dev"}, UpdateIdentity{Version: "1.2.3"}, true},
		{"absent running", UpdateIdentity{}, UpdateIdentity{Version: "1.2.3"}, true},
		{"unparseable published", UpdateIdentity{Version: "1.2.3"}, UpdateIdentity{Version: "dev"}, false},
		{"absent published", UpdateIdentity{Version: "1.2.3"}, UpdateIdentity{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := releaseUpdateAvailable(tc.current, tc.published); got != tc.want {
				t.Fatalf("releaseUpdateAvailable(%+v, %+v) = %v, want %v", tc.current, tc.published, got, tc.want)
			}
		})
	}
}
