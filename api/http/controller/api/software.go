package api

import (
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

// Software serves the public client update surface. Every route answers with
// Cache-Control: no-store because a release can be revoked at any moment, and
// no route logs or echoes the channel capability, a signed URL or a body.
type Software struct{}

// SoftwareUpdateVersionAnswer is the update probe answer. An empty URL means
// nothing is currently approved for the presented channel.
type SoftwareUpdateVersionAnswer struct {
	URL string `json:"url"`
}

// softwareUpdateError writes a generic error. Callers never pass stored
// values, channel keys or signed URLs.
func softwareUpdateError(c *gin.Context, status int, message string) {
	c.Header("Cache-Control", "no-store")
	c.JSON(status, gin.H{"error": message})
}

// softwareUpdateFailed maps release errors to the public contract without
// echoing their cause: the cause may name a channel, a store key or a backend
// detail that must not leave the process.
func softwareUpdateFailed(c *gin.Context, err error) {
	switch {
	case service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorNotFound),
		service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorInvalid):
		softwareUpdateError(c, http.StatusNotFound, "release not found")
	case service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorUnavailable):
		softwareUpdateError(c, http.StatusServiceUnavailable, "update storage is unavailable")
	default:
		softwareUpdateError(c, http.StatusInternalServerError, "update request failed")
	}
}

// softwareUpdateOrigin resolves the absolute origin for the update URL:
// public-api-server, then api-server, then the validated request host. The host
// is never logged; it only appears in the returned URL.
func softwareUpdateOrigin(c *gin.Context) (string, bool) {
	for _, configured := range []string{
		global.Config.Rustdesk.PublicApiServer,
		global.Config.Rustdesk.ApiServer,
	} {
		if origin, ok := normalizeSoftwareUpdateOrigin(configured); ok {
			return origin, true
		}
	}
	host := c.Request.Host
	if !validSoftwareUpdateHost(host) {
		return "", false
	}
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + host, true
}

// normalizeSoftwareUpdateOrigin accepts an absolute http(s) origin without
// query or fragment and without control characters.
func normalizeSoftwareUpdateOrigin(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return "", false
		}
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	return strings.TrimRight(value, "/"), true
}

// validSoftwareUpdateHost bounds a request Host to an ASCII authority with no
// CRLF, whitespace, userinfo or path.
func validSoftwareUpdateHost(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	for _, char := range host {
		if char <= 0x20 || char >= 0x7f || strings.ContainsRune(`/\?#@`, char) {
			return false
		}
	}
	parsed, err := url.Parse("http://" + host)
	if err != nil || parsed.Host != host || parsed.Hostname() == "" || parsed.User != nil || parsed.Path != "" {
		return false
	}
	return true
}

// LatestVersion answers the update probe. The request body is deliberately
// never read: channel and platform are query values, and the body is bounded by
// the global BodyLimit middleware.
// @Tags SoftwareUpdate
// @Summary Probe the latest approved client version
// @Description Public update probe. The body is ignored. Returns an absolute URL to the approved release tag for the channel, or an empty URL when nothing is active. Only administrator-approved releases are advertised.
// @Accept json
// @Produce json
// @Param channel query string true "Opaque update channel capability"
// @Param platform query string false "Client platform; without it the highest active version is chosen"
// @Success 200 {object} SoftwareUpdateVersionAnswer "Update URL, empty when no release is active"
// @Failure 500 {object} map[string]string "Update resolution failed"
// @Router /software/version/latest [post]
func (s *Software) LatestVersion(c *gin.Context) {
	release, err := service.AllService.SoftwareReleaseService.LatestForChannel(c.Query("channel"), c.Query("platform"))
	if err != nil {
		if service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorNotFound) ||
			service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorInvalid) {
			c.Header("Cache-Control", "no-store")
			c.JSON(http.StatusOK, SoftwareUpdateVersionAnswer{})
			return
		}
		softwareUpdateFailed(c, err)
		return
	}
	origin, ok := softwareUpdateOrigin(c)
	if !ok {
		softwareUpdateError(c, http.StatusBadRequest, "update origin is unavailable")
		return
	}
	query := url.Values{}
	query.Set("channel", release.Channel)
	query.Set("platform", release.Platform)
	location := "/api/software/releases/tag/" + url.PathEscape(release.Version) + "?" + query.Encode()
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, SoftwareUpdateVersionAnswer{URL: origin + location})
}

// LatestRelease redirects to the tag of the latest approved release. The last
// path segment is the version so stock clients can read it from the URL.
// @Tags SoftwareUpdate
// @Summary Redirect to the latest approved release
// @Description Public permanent update URL. Redirects (relative Location) to /api/software/releases/tag/<version>?channel=...&platform=... and answers 404 when nothing is active for the channel.
// @Produce json
// @Param channel query string true "Opaque update channel capability"
// @Param platform query string false "Client platform; without it the highest active version is chosen"
// @Success 302 {string} string "Relative redirect to the release tag"
// @Failure 404 {object} map[string]string "No active release"
// @Router /software/releases/latest [get]
func (s *Software) LatestRelease(c *gin.Context) {
	release, err := service.AllService.SoftwareReleaseService.LatestForChannel(c.Query("channel"), c.Query("platform"))
	if err != nil {
		softwareUpdateFailed(c, err)
		return
	}
	query := url.Values{}
	query.Set("channel", release.Channel)
	query.Set("platform", release.Platform)
	c.Header("Cache-Control", "no-store")
	c.Header("Location", "/api/software/releases/tag/"+url.PathEscape(release.Version)+"?"+query.Encode())
	c.Status(http.StatusFound)
}

// Tag describes one approved version, as JSON or a minimal HTML page. A
// malformed version is a request error; a version that is not active for the
// channel is not found.
// @Tags SoftwareUpdate
// @Summary Describe an approved release
// @Description Public release description built from the approved snapshot. Accept: text/html renders a minimal link page, otherwise JSON. Malformed versions answer 400; versions not active for the channel answer 404.
// @Produce json
// @Produce html
// @Param version path string true "Release version"
// @Param channel query string true "Opaque update channel capability"
// @Param platform query string false "Limit assets to one platform"
// @Success 200 {object} service.SoftwareUpdateTag "Release description"
// @Failure 400 {object} map[string]string "Malformed version"
// @Failure 404 {object} map[string]string "Version is not active"
// @Router /software/releases/tag/{version} [get]
func (s *Software) Tag(c *gin.Context) {
	version := c.Param("version")
	if !utils.ValidateBuildVersion(version) {
		softwareUpdateError(c, http.StatusBadRequest, "invalid version")
		return
	}
	releases, err := service.AllService.SoftwareReleaseService.ReleaseForVersion(c.Query("channel"), version)
	if err != nil {
		softwareUpdateFailed(c, err)
		return
	}
	if platform := strings.ToLower(strings.TrimSpace(c.Query("platform"))); platform != "" {
		filtered := make([]*model.SoftwareRelease, 0, len(releases))
		for _, release := range releases {
			if release.Platform == platform {
				filtered = append(filtered, release)
			}
		}
		releases = filtered
	}
	view, err := service.SoftwareUpdateTagFor(releases)
	if err != nil {
		softwareUpdateFailed(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	if strings.Contains(c.GetHeader("Accept"), "text/html") {
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.String(http.StatusOK, renderSoftwareUpdatePage(view))
		return
	}
	c.JSON(http.StatusOK, view)
}

// Download serves one approved asset. The local backend streams the exact
// stored bytes with Range/HEAD support; a remote backend answers 302 to a
// short-lived signed URL. custom_.txt is the derived exception: its
// public-transformed content is served from either backend, never the raw
// private bytes. Other private snapshot entries and unknown or traversing names
// are never served.
// @Tags SoftwareUpdate
// @Summary Download an approved release asset
// @Description Public asset route. Resolves the active release, then streams the exact local artifact (Range and HEAD supported) or redirects to a short-lived signed URL on S3. Unknown, private or traversing names answer 404.
// @Produce octet-stream
// @Param channel path string true "Opaque update channel capability"
// @Param platform path string true "Client platform"
// @Param name path string true "Flat asset name from the approved snapshot"
// @Success 200 {file} binary "Artifact bytes"
// @Success 302 {string} string "Short-lived signed URL on a remote backend"
// @Failure 404 {object} map[string]string "Asset is not available"
// @Router /software/download/{channel}/{platform}/{name} [get]
func (s *Software) Download(c *gin.Context) {
	handle, err := service.AllService.SoftwareReleaseService.OpenReleaseAsset(
		c.Param("channel"), c.Param("platform"), c.Param("name"),
	)
	if err != nil {
		softwareUpdateFailed(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	if handle.SignedURL != "" {
		c.Header("Location", handle.SignedURL)
		c.Status(http.StatusFound)
		return
	}
	if handle.Contents != nil {
		// A derived public asset (custom_.txt): the transformed bytes are
		// served directly, never a redirect to the private stored object.
		c.Header("Content-Disposition", softwareUpdateDisposition(handle.Name))
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, "text/plain; charset=utf-8", handle.Contents)
		return
	}
	if handle.Reader == nil {
		softwareUpdateFailed(c, errors.New("release asset stream is missing"))
		return
	}
	defer handle.Reader.Close()
	seeker, ok := handle.Reader.(io.ReadSeeker)
	if !ok {
		softwareUpdateFailed(c, errors.New("release asset stream is not seekable"))
		return
	}
	c.Header("Content-Type", softwareUpdateContentType(handle.Name))
	c.Header("Content-Disposition", softwareUpdateDisposition(handle.Name))
	c.Header("X-Content-Type-Options", "nosniff")
	http.ServeContent(c.Writer, c.Request, handle.Name, time.Time{}, seeker)
}

// softwareUpdateContentType is an allowlist: markup types such as text/html or
// image/svg+xml are never echoed from an artifact extension.
func softwareUpdateContentType(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".json":
		return "application/json"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".zip":
		return "application/zip"
	case ".gz":
		return "application/gzip"
	case ".deb":
		return "application/vnd.debian.binary-package"
	case ".rpm":
		return "application/x-rpm"
	case ".apk":
		return "application/vnd.android.package-archive"
	default:
		return "application/octet-stream"
	}
}

// softwareUpdateDisposition builds an attachment header from a sanitized
// filename, so quotes, separators or control bytes in an artifact name cannot
// inject another header parameter.
func softwareUpdateDisposition(name string) string {
	safe := make([]rune, 0, len(name))
	for _, char := range name {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z',
			char >= '0' && char <= '9', char == '.', char == '-', char == '_':
			safe = append(safe, char)
		default:
			safe = append(safe, '_')
		}
	}
	filename := strings.Trim(string(safe), ".")
	if filename == "" {
		filename = "download"
	}
	return `attachment; filename="` + filename + `"`
}

// renderSoftwareUpdatePage is the minimal HTML alternative. Only public assets
// get a link; values are escaped for both text and attributes.
func renderSoftwareUpdatePage(view *service.SoftwareUpdateTag) string {
	var page strings.Builder
	page.WriteString("<!doctype html><html><head><meta charset=\"utf-8\"><title>")
	page.WriteString(html.EscapeString("DeskForge update " + view.TagName))
	page.WriteString("</title></head><body><h1>")
	page.WriteString(html.EscapeString("DeskForge update " + view.TagName))
	page.WriteString("</h1><ul>")
	for _, asset := range view.Assets {
		if asset.BrowserDownloadURL == "" {
			continue
		}
		fmt.Fprintf(&page, `<li><a href="%s">%s</a> (%d bytes)</li>`,
			html.EscapeString(asset.BrowserDownloadURL), html.EscapeString(asset.Name), asset.Size)
	}
	page.WriteString("</ul></body></html>")
	return page.String()
}
