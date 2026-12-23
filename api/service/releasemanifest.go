package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ReleaseManifestVersion is the manifest contract version this build
// understands. A manifest that declares another version is refused instead of
// being half-read.
const ReleaseManifestVersion = 1

// ReleaseManifestURL is the published location of the newest release
// manifest. It is a fixed constant on an allowlisted host: the update check
// never follows an operator-supplied URL, so it cannot be pointed at an
// internal service.
const ReleaseManifestURL = "https://github.com/bashrusakh/DeskForge/releases/latest/download/release-manifest.json"

// releaseManifestHosts are the only hosts a manifest request may reach. The
// published asset is served from github.com, which redirects to the GitHub
// release-asset host (verified against a live public release asset); every
// redirect is checked against this list.
var releaseManifestHosts = map[string]bool{
	"github.com":                           true,
	"release-assets.githubusercontent.com": true,
}

// releaseManifestMaxBytes bounds the manifest body. The published document
// is a few hundred kilobytes at most.
const releaseManifestMaxBytes = 1 << 20

// releaseManifestTimeout bounds one manifest request.
const releaseManifestTimeout = 15 * time.Second

// ReleaseManifest is the published release manifest. The generator
// (.github/scripts/release-manifest.mjs) publishes it; this reader consumes
// the fields the upgrade check needs and ignores the rest.
type ReleaseManifest struct {
	ManifestVersion int                       `json:"manifest_version"`
	GeneratedAt     string                    `json:"generated_at"`
	Release         ReleaseManifestIdentity   `json:"release"`
	Image           *ReleaseManifestImage     `json:"image,omitempty"`
	Database        ReleaseManifestDatabase   `json:"database"`
	EnvSchema       []ReleaseManifestEnv      `json:"env_schema"`
	Compose         map[string]string         `json:"compose"`
	Advisories      []ReleaseManifestAdvisory `json:"advisories"`
}

// ReleaseManifestIdentity is the released version's identity.
type ReleaseManifestIdentity struct {
	Tag             string `json:"tag"`
	Version         string `json:"version"`
	Commit          string `json:"commit"`
	Channel         string `json:"channel"`
	ReleaseNotesURL string `json:"release_notes_url,omitempty"`
	ManifestURL     string `json:"manifest_url,omitempty"`
}

// ReleaseManifestImage is the published image of one release.
type ReleaseManifestImage struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest,omitempty"`
}

// ReleaseManifestDatabase is the schema state of one release.
type ReleaseManifestDatabase struct {
	SchemaVersion          int                        `json:"schema_version"`
	IrreversibleMigrations []ReleaseManifestMigration `json:"irreversible_migrations"`
}

// ReleaseManifestMigration is one migration whose data change cannot be
// undone by the migration itself.
type ReleaseManifestMigration struct {
	Version int    `json:"version"`
	Summary string `json:"summary"`
}

// ReleaseManifestEnv is one operator environment setting of the released
// template. A secret setting never carries a value.
type ReleaseManifestEnv struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Scope       string `json:"scope"`
	Sensitivity string `json:"sensitivity"`
	Example     string `json:"example,omitempty"`
	Active      bool   `json:"active"`
}

// ReleaseManifestAdvisory is one published advisory of a release.
type ReleaseManifestAdvisory struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Summary  string `json:"summary"`
	URL      string `json:"url,omitempty"`
}

// ReleaseManifestFetcher retrieves a release manifest document. Tests inject
// a fake; the production fetcher only reaches the allowlisted hosts.
type ReleaseManifestFetcher func(ctx context.Context, url string) ([]byte, error)

// releaseManifestClient is the HTTP client of the manifest fetcher. It follows
// only redirects to allowlisted hosts.
func releaseManifestClient() *http.Client {
	return &http.Client{
		Timeout: releaseManifestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if !releaseManifestHosts[strings.ToLower(req.URL.Hostname())] {
				return fmt.Errorf("release manifest redirect to %q is not allowed", req.URL.Hostname())
			}
			return nil
		},
	}
}

// NewReleaseManifestFetcher returns the production fetcher. It accepts only
// allowlisted hosts, follows only allowlisted redirects and reads a bounded
// body within a bounded time.
func NewReleaseManifestFetcher() ReleaseManifestFetcher {
	return newReleaseManifestFetcher(releaseManifestClient())
}

// newReleaseManifestFetcher adapts one client so tests can drive the redirect
// policy with an injected transport instead of the network.
func newReleaseManifestFetcher(client *http.Client) ReleaseManifestFetcher {
	return func(ctx context.Context, rawURL string) ([]byte, error) {
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return nil, fmt.Errorf("release manifest URL: %w", err)
		}
		if parsed.Scheme != "https" {
			return nil, fmt.Errorf("release manifest scheme %q is not allowed", parsed.Scheme)
		}
		if !releaseManifestHosts[strings.ToLower(parsed.Hostname())] {
			return nil, fmt.Errorf("release manifest host %q is not allowed", parsed.Hostname())
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Accept", "application/json")
		response, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("release manifest request returned status %d", response.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, releaseManifestMaxBytes+1))
		if err != nil {
			return nil, err
		}
		if len(body) > releaseManifestMaxBytes {
			return nil, errors.New("release manifest is too large")
		}
		return body, nil
	}
}

// ParseReleaseManifest decodes and validates a published release manifest.
func ParseReleaseManifest(data []byte) (*ReleaseManifest, error) {
	var manifest ReleaseManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("release manifest: %w", err)
	}
	if manifest.ManifestVersion != ReleaseManifestVersion {
		return nil, fmt.Errorf("release manifest version %d is not supported", manifest.ManifestVersion)
	}
	if strings.TrimSpace(manifest.Release.Tag) == "" {
		return nil, errors.New("release manifest has no release tag")
	}
	return &manifest, nil
}

// UpdateCheckStatus classifies the outcome of one explicit update check.
const (
	// UpdateCheckUpToDate means the published release is not newer than the
	// running build.
	UpdateCheckUpToDate = "up_to_date"
	// UpdateCheckAvailable means the published release is newer than the
	// running build.
	UpdateCheckAvailable = "update_available"
	// UpdateCheckUnavailable means the manifest could not be read. The
	// running release stays in place; nothing was changed.
	UpdateCheckUnavailable = "unavailable"
)

// UpdateIdentity identifies one release or the running build. Commit is the
// build identity for display only: it never orders releases, because two
// commits of the same version (a rebuild or a reordered tag) are not newer or
// older than each other.
type UpdateIdentity struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Channel string `json:"channel,omitempty"`
	Tag     string `json:"tag,omitempty"`
	Beta    bool   `json:"beta,omitempty"`
}

// UpdateCheckResult is the result of one explicit update check. It never
// carries the manifest body: only the published identity, the release notes
// link and the published advisory entries.
type UpdateCheckResult struct {
	Status                 string                     `json:"status"`
	Available              bool                       `json:"available"`
	Current                UpdateIdentity             `json:"current"`
	Latest                 *UpdateIdentity            `json:"latest,omitempty"`
	ReleaseNotesURL        string                     `json:"release_notes_url,omitempty"`
	ManifestURL            string                     `json:"manifest_url,omitempty"`
	Advisories             []ReleaseManifestAdvisory  `json:"advisories,omitempty"`
	SchemaVersion          int                        `json:"schema_version,omitempty"`
	IrreversibleMigrations []ReleaseManifestMigration `json:"irreversible_migrations,omitempty"`
	Message                string                     `json:"message,omitempty"`
}

// CheckReleaseUpdate compares the running build with the published release
// manifest. The fetch is explicit: no startup path or page load calls this,
// and a failed or unreadable manifest is reported as an unavailable check
// instead of an error, so an offline server keeps serving.
func CheckReleaseUpdate(ctx context.Context, fetcher ReleaseManifestFetcher, current UpdateIdentity) (*UpdateCheckResult, error) {
	if fetcher == nil {
		return nil, errors.New("release update check requires a manifest fetcher")
	}
	data, err := fetcher(ctx, ReleaseManifestURL)
	if err != nil {
		return &UpdateCheckResult{
			Status:  UpdateCheckUnavailable,
			Current: current,
			Message: "the release manifest could not be read; the server stays on the running release",
		}, nil
	}
	manifest, err := ParseReleaseManifest(data)
	if err != nil {
		return &UpdateCheckResult{
			Status:  UpdateCheckUnavailable,
			Current: current,
			Message: "the published release manifest could not be understood; the server stays on the running release",
		}, nil
	}
	published := UpdateIdentity{
		Version: manifest.Release.Version,
		Commit:  manifest.Release.Commit,
		Channel: manifest.Release.Channel,
		Tag:     manifest.Release.Tag,
	}
	result := &UpdateCheckResult{
		Current:                current,
		Latest:                 &published,
		ReleaseNotesURL:        manifest.Release.ReleaseNotesURL,
		ManifestURL:            manifest.Release.ManifestURL,
		Advisories:             manifest.Advisories,
		SchemaVersion:          manifest.Database.SchemaVersion,
		IrreversibleMigrations: manifest.Database.IrreversibleMigrations,
	}
	if releaseUpdateAvailable(current, published) {
		result.Status = UpdateCheckAvailable
		result.Available = true
		return result, nil
	}
	result.Status = UpdateCheckUpToDate
	return result, nil
}

// releaseUpdateAvailable reports whether the published release is newer than
// the running build. Only the version ordering decides it: a greater published
// version is an update, an equal version is up to date (a beta build already
// contains the stable release of its version) and a lower one is not an
// update. A commit difference never claims a newer release. When the running
// version cannot be parsed, a named published version is reported because the
// running build cannot be proven current; when the published version cannot
// be parsed, no update is claimed.
func releaseUpdateAvailable(current, published UpdateIdentity) bool {
	if _, ok := parseReleaseVersion(current.Version); !ok {
		return strings.TrimSpace(published.Version) != ""
	}
	comparison, ok := compareReleaseVersions(published.Version, current.Version)
	return ok && comparison > 0
}

// compareReleaseVersions compares two MAJOR.MINOR.PATCH versions. It reports
// false when either version is not a plain release version.
func compareReleaseVersions(a, b string) (int, bool) {
	left, ok := parseReleaseVersion(a)
	if !ok {
		return 0, false
	}
	right, ok := parseReleaseVersion(b)
	if !ok {
		return 0, false
	}
	for i := range left {
		if left[i] != right[i] {
			if left[i] > right[i] {
				return 1, true
			}
			return -1, true
		}
	}
	return 0, true
}

// parseReleaseVersion reads a MAJOR.MINOR.PATCH version, with an optional
// leading "v".
func parseReleaseVersion(value string) ([3]int, bool) {
	var parsed [3]int
	trimmed := strings.TrimPrefix(strings.TrimSpace(value), "v")
	if trimmed == "" {
		return parsed, false
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) != len(parsed) {
		return parsed, false
	}
	for i, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 {
			return parsed, false
		}
		parsed[i] = number
	}
	return parsed, true
}
