package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/router"
	"rustdesk-server/api/lib/artifactstore"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

const (
	updateTestChannel = "capabilitychannel11"
	updateTestVersion = "1.2.3"
)

var updateTestExecutable = []byte("0123456789abcdef")

// signedStore keeps a local backend and only adds presigning, so the remote
// branch is exercised without network or credentials.
type signedStore struct {
	artifactstore.Store
	url string
}

func (s signedStore) SignedURL(context.Context, string, time.Duration) (string, error) {
	return s.url, nil
}

type updateFixture struct {
	engine  *gin.Engine
	db      *gorm.DB
	channel string
	build   *model.CustomBuild
	exe     []byte
	private []byte
	store   artifactstore.Store
	signed  string
}

// updateTestPrivateJSON carries one non-secret setting and the fields an update
// cannot deliver.
const updateTestPrivateJSON = `{"conn-type":"outgoing","password":"password-secret","app-name":"rustqs","default-settings":{"allow-hide-cm":"Y","verification-method":"use-permanent-password","enable-audio":"Y","theme":"dark"}}`

func updateTestDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// newUpdateFixture seeds one approved windows release in a local artifact
// store and registers the real public router.
func newUpdateFixture(t *testing.T, remote bool) *updateFixture {
	t.Helper()
	t.Setenv(utils.SecretEncryptionKeyEnv, "software-update-test-key")
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "update.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.CustomBuild{}, &model.SoftwareRelease{}); err != nil {
		t.Fatalf("migrate update models: %v", err)
	}

	store, err := artifactstore.NewLocal(t.TempDir())
	if err != nil {
		t.Fatalf("local artifact store: %v", err)
	}
	private := []byte(base64.StdEncoding.EncodeToString([]byte(updateTestPrivateJSON)))
	build := &model.CustomBuild{
		Status:                model.CustomBuildStatusDone,
		Platform:              "windows",
		AppName:               "rustqs",
		Version:               updateTestVersion,
		CustomJson:            `{"enable_audio":true}`,
		PublishedDigest:       strings.Repeat("a", 64),
		PublicationRecordedAt: time.Now().Unix(),
	}
	if err := db.Create(build).Error; err != nil {
		t.Fatalf("create build: %v", err)
	}
	fingerprint, err := service.SettingsFingerprint(build)
	if err != nil {
		t.Fatalf("settings fingerprint: %v", err)
	}
	assets := []model.SoftwareReleaseAsset{
		{Name: "custom_.txt", Size: int64(len(private)), SHA256: updateTestDigest(private), Private: true},
		{Name: "rustqs.exe", Size: int64(len(updateTestExecutable)), SHA256: updateTestDigest(updateTestExecutable)},
	}
	assetsJSON, err := model.EncodeSoftwareReleaseAssets(assets)
	if err != nil {
		t.Fatalf("encode assets: %v", err)
	}
	marker, err := json.Marshal(map[string]any{
		"schema_version":   1,
		"build_id":         build.Id,
		"version":          build.Version,
		"published_digest": build.PublishedDigest,
		"files": []map[string]any{
			{"name": "custom_.txt", "size": len(private), "sha256": updateTestDigest(private)},
			{"name": "rustqs.exe", "size": len(updateTestExecutable), "sha256": updateTestDigest(updateTestExecutable)},
		},
	})
	if err != nil {
		t.Fatalf("encode marker: %v", err)
	}
	ctx := context.Background()
	for key, data := range map[string][]byte{
		fmt.Sprintf("state/%d/published.json", build.Id): marker,
		fmt.Sprintf("output/%d/custom_.txt", build.Id):   private,
		fmt.Sprintf("output/%d/rustqs.exe", build.Id):    updateTestExecutable,
	} {
		if _, err := store.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
			t.Fatalf("store %s: %v", key, err)
		}
	}
	release := &model.SoftwareRelease{
		Channel:             updateTestChannel,
		Platform:            "windows",
		AppName:             "rustqs",
		Version:             updateTestVersion,
		BuildId:             build.Id,
		PublishedDigest:     build.PublishedDigest,
		AssetsJSON:          model.SoftwareReleaseAssetsJSON(assetsJSON),
		State:               model.SoftwareReleaseStateActive,
		SettingsFingerprint: fingerprint,
		ApprovedAt:          1700000000,
	}
	if err := db.Create(release).Error; err != nil {
		t.Fatalf("create release: %v", err)
	}

	previousDB, previousServices := service.DB, service.AllService
	previousStore, previousRemote := service.ArtifactStoreFor, service.ArtifactStoreIsRemote
	previousConfig, previousLimiter := global.Config, global.RateLimiter
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		service.ArtifactStoreFor, service.ArtifactStoreIsRemote = previousStore, previousRemote
		global.Config, global.RateLimiter = previousConfig, previousLimiter
	})
	service.DB = db
	service.AllService = &service.Service{SoftwareReleaseService: &service.SoftwareReleaseService{}}
	service.ArtifactStoreFor = func() (artifactstore.Store, error) { return store, nil }
	service.ArtifactStoreIsRemote = func() bool { return remote }
	global.Config = config.Config{Rustdesk: config.Rustdesk{PublicApiServer: "https://updates.example.test"}}
	global.RateLimiter = nil

	dir := t.TempDir()
	templateDir := filepath.Join(dir, "resources", "templates")
	if err := os.MkdirAll(templateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templateDir, "index.html"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	engine := gin.New()
	router.ApiInit(engine)

	fixture := &updateFixture{
		engine: engine, db: db, channel: updateTestChannel, build: build,
		exe: updateTestExecutable, private: private, store: store,
	}
	if remote {
		fixture.signed = "https://objects.example.test/bucket/output/1/rustqs.exe?X-Amz-Signature=short-lived"
		service.ArtifactStoreFor = func() (artifactstore.Store, error) {
			return signedStore{Store: store, url: fixture.signed}, nil
		}
	}
	return fixture
}

// addRelease seeds one more approved release row for the fixture channel, with
// a committed marker that agrees with its snapshot.
func (f *updateFixture) addRelease(t *testing.T, platform, version string, files map[string]string) *model.CustomBuild {
	t.Helper()
	build := &model.CustomBuild{
		Status:                model.CustomBuildStatusDone,
		Platform:              platform,
		AppName:               "rustqs",
		Version:               version,
		CustomJson:            `{"enable_audio":true}`,
		PublishedDigest:       strings.Repeat("c", 64),
		PublicationRecordedAt: time.Now().Unix(),
	}
	if err := f.db.Create(build).Error; err != nil {
		t.Fatalf("create %s build: %v", platform, err)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	assets := make([]model.SoftwareReleaseAsset, 0, len(names))
	markerFiles := make([]map[string]any, 0, len(names))
	for _, name := range names {
		contents := files[name]
		digest := updateTestDigest([]byte(contents))
		assets = append(assets, model.SoftwareReleaseAsset{Name: name, Size: int64(len(contents)), SHA256: digest})
		markerFiles = append(markerFiles, map[string]any{"name": name, "size": len(contents), "sha256": digest})
	}
	assetsJSON, err := model.EncodeSoftwareReleaseAssets(assets)
	if err != nil {
		t.Fatalf("encode %s assets: %v", platform, err)
	}
	marker, err := json.Marshal(map[string]any{
		"schema_version":   1,
		"build_id":         build.Id,
		"version":          build.Version,
		"published_digest": build.PublishedDigest,
		"files":            markerFiles,
	})
	if err != nil {
		t.Fatalf("encode %s marker: %v", platform, err)
	}
	markerKey := fmt.Sprintf("state/%d/published.json", build.Id)
	if _, err := f.store.Put(context.Background(), markerKey, bytes.NewReader(marker), int64(len(marker))); err != nil {
		t.Fatalf("store %s marker: %v", platform, err)
	}
	fingerprint, err := service.SettingsFingerprint(build)
	if err != nil {
		t.Fatalf("%s settings fingerprint: %v", platform, err)
	}
	if err := f.db.Create(&model.SoftwareRelease{
		Channel:             f.channel,
		Platform:            platform,
		AppName:             build.AppName,
		Version:             version,
		BuildId:             build.Id,
		PublishedDigest:     build.PublishedDigest,
		AssetsJSON:          model.SoftwareReleaseAssetsJSON(assetsJSON),
		State:               model.SoftwareReleaseStateActive,
		SettingsFingerprint: fingerprint,
		ApprovedAt:          1700000000,
	}).Error; err != nil {
		t.Fatalf("create %s release: %v", platform, err)
	}
	return build
}

func (f *updateFixture) serve(t *testing.T, method, target string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, body)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	f.engine.ServeHTTP(recorder, request)
	return recorder
}

func (f *updateFixture) downloadPath(name string) string {
	return "/api/software/download/" + f.channel + "/windows/" + url.PathEscape(name)
}

func assertNoStore(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

// TestSoftwareUpdateVersionEndpoint pins the probe answer: absolute URL for an
// approved channel, empty URL otherwise, and the request body is never read.
func TestSoftwareUpdateVersionEndpoint(t *testing.T) {
	f := newUpdateFixture(t, false)
	recorder := f.serve(t, http.MethodPost,
		"/api/software/version/latest?channel="+f.channel+"&platform=windows",
		strings.NewReader(`{"ignored":`), nil) // deliberately invalid JSON: the body is ignored
	if recorder.Code != http.StatusOK {
		t.Fatalf("version status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	assertNoStore(t, recorder)
	var answer struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("version answer: %v", err)
	}
	query := url.Values{}
	query.Set("channel", f.channel)
	query.Set("platform", "windows")
	want := "https://updates.example.test/api/software/releases/tag/" + updateTestVersion + "?" + query.Encode()
	if answer.URL != want {
		t.Fatalf("version URL = %q, want %q", answer.URL, want)
	}

	empty := f.serve(t, http.MethodPost, "/api/software/version/latest?channel=UnknownCapability01", nil, nil)
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), `"url":""`) {
		t.Fatalf("unknown channel answer = %d %s, want 200 with an empty URL", empty.Code, empty.Body.String())
	}
	assertNoStore(t, empty)
}

// TestSoftwareUpdateOriginFallback pins the origin order: public API server,
// then API server, then the validated request host.
func TestSoftwareUpdateOriginFallback(t *testing.T) {
	f := newUpdateFixture(t, false)
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })

	global.Config.Rustdesk.PublicApiServer = ""
	global.Config.Rustdesk.ApiServer = "https://internal.example.test"
	recorder := f.serve(t, http.MethodPost, "/api/software/version/latest?channel="+f.channel, nil, nil)
	if !strings.Contains(recorder.Body.String(), `"url":"https://internal.example.test/`) {
		t.Fatalf("api-server fallback answer = %s", recorder.Body.String())
	}

	global.Config.Rustdesk.PublicApiServer = ""
	global.Config.Rustdesk.ApiServer = ""
	request := httptest.NewRequest(http.MethodPost, "/api/software/version/latest?channel="+f.channel, nil)
	request.Host = "client.example.test:21114"
	hostRecorder := httptest.NewRecorder()
	f.engine.ServeHTTP(hostRecorder, request)
	if !strings.Contains(hostRecorder.Body.String(), `"url":"http://client.example.test:21114/`) {
		t.Fatalf("request-host fallback answer = %s", hostRecorder.Body.String())
	}

	request = httptest.NewRequest(http.MethodPost, "/api/software/version/latest?channel="+f.channel, nil)
	request.Host = "bad\r\nhost"
	invalid := httptest.NewRecorder()
	f.engine.ServeHTTP(invalid, request)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid host status = %d, want 400", invalid.Code)
	}
}

// TestSoftwareUpdateLatestRedirect pins the permanent update URL: a relative
// redirect ending in the version, and an immediate 404 after revoke.
func TestSoftwareUpdateLatestRedirect(t *testing.T) {
	f := newUpdateFixture(t, false)
	recorder := f.serve(t, http.MethodGet, "/api/software/releases/latest?channel="+f.channel, nil, nil)
	if recorder.Code != http.StatusFound {
		t.Fatalf("latest status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	assertNoStore(t, recorder)
	location := recorder.Header().Get("Location")
	if !strings.HasSuffix(location, "/tag/"+updateTestVersion+"?channel="+f.channel+"&platform=windows") {
		t.Fatalf("Location = %q, want the version as the last path segment", location)
	}

	if err := f.db.Model(&model.SoftwareRelease{}).Where("channel = ?", f.channel).
		Update("state", model.SoftwareReleaseStateRevoked).Error; err != nil {
		t.Fatalf("revoke release: %v", err)
	}
	revoked := f.serve(t, http.MethodGet, "/api/software/releases/latest?channel="+f.channel, nil, nil)
	if revoked.Code != http.StatusNotFound {
		t.Fatalf("revoked latest status = %d, want 404 on the next request", revoked.Code)
	}
	assertNoStore(t, revoked)
	if strings.Contains(revoked.Body.String(), f.channel) {
		t.Fatalf("error body echoed the channel capability: %s", revoked.Body.String())
	}
}

// TestSoftwareUpdatePlatformURLResolvesItsOwnRelease pins that each row's
// update_url carries its platform, so two platform rows of one channel do not
// resolve to each other's version.
func TestSoftwareUpdatePlatformURLResolvesItsOwnRelease(t *testing.T) {
	f := newUpdateFixture(t, false)
	f.addRelease(t, "linux", "2.0.0", map[string]string{"rustqs-2.0.0.deb": "deb"})

	var releases []model.SoftwareRelease
	if err := f.db.Where("channel = ?", f.channel).Find(&releases).Error; err != nil {
		t.Fatalf("read releases: %v", err)
	}
	if len(releases) != 2 {
		t.Fatalf("releases = %d, want 2", len(releases))
	}
	for _, release := range releases {
		safe, err := release.Safe()
		if err != nil {
			t.Fatalf("safe view: %v", err)
		}
		if !strings.Contains(safe.UpdateUrl, "platform="+release.Platform) {
			t.Fatalf("update URL %q omits platform %q", safe.UpdateUrl, release.Platform)
		}
		recorder := f.serve(t, http.MethodGet, safe.UpdateUrl, nil, nil)
		if recorder.Code != http.StatusFound {
			t.Fatalf("GET %s status = %d, want 302", safe.UpdateUrl, recorder.Code)
		}
		location := recorder.Header().Get("Location")
		if !strings.Contains(location, "/tag/"+release.Version) || !strings.Contains(location, "platform="+release.Platform) {
			t.Fatalf("Location for %s = %q, want version %s on platform %s", safe.UpdateUrl, location, release.Version, release.Platform)
		}
	}
}

// TestSoftwareUpdateTag pins the JSON and HTML descriptions, snapshot-only
// assets, private redaction and version error mapping.
func TestSoftwareUpdateTag(t *testing.T) {
	f := newUpdateFixture(t, false)
	recorder := f.serve(t, http.MethodGet, "/api/software/releases/tag/"+updateTestVersion+"?channel="+f.channel, nil,
		map[string]string{"Accept": "application/json"})
	if recorder.Code != http.StatusOK {
		t.Fatalf("tag status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	assertNoStore(t, recorder)
	var tag service.SoftwareUpdateTag
	if err := json.Unmarshal(recorder.Body.Bytes(), &tag); err != nil {
		t.Fatalf("tag JSON: %v", err)
	}
	if tag.TagName != updateTestVersion || len(tag.Assets) != 2 {
		t.Fatalf("tag = %#v, want version and exactly the approved snapshot assets", tag)
	}
	wantPublic, err := service.PublicCustomTxt(string(f.private))
	if err != nil {
		t.Fatalf("public custom_.txt: %v", err)
	}
	for _, asset := range tag.Assets {
		switch asset.Name {
		case "custom_.txt":
			if !asset.Private || asset.SHA256 != updateTestDigest([]byte(wantPublic)) ||
				asset.Size != int64(len(wantPublic)) ||
				asset.BrowserDownloadURL != f.downloadPath("custom_.txt") {
				t.Fatalf("derived private tag asset = %#v", asset)
			}
			if asset.SHA256 == updateTestDigest(f.private) || asset.Size == int64(len(f.private)) {
				t.Fatalf("tag asset exposed raw private metadata: %#v", asset)
			}
		case "rustqs.exe":
			if asset.Private || asset.SHA256 != updateTestDigest(f.exe) ||
				asset.BrowserDownloadURL != "/api/software/download/"+f.channel+"/windows/rustqs.exe" {
				t.Fatalf("public tag asset = %#v", asset)
			}
		default:
			t.Fatalf("unexpected tag asset %#v", asset)
		}
	}
	if strings.Contains(recorder.Body.String(), updateTestDigest(f.private)) {
		t.Fatalf("tag response exposed the raw private digest: %s", recorder.Body.String())
	}

	htmlRecorder := f.serve(t, http.MethodGet, "/api/software/releases/tag/"+updateTestVersion+"?channel="+f.channel, nil,
		map[string]string{"Accept": "text/html"})
	if htmlRecorder.Code != http.StatusOK || !strings.HasPrefix(htmlRecorder.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("html tag = %d %q", htmlRecorder.Code, htmlRecorder.Header().Get("Content-Type"))
	}
	if !strings.Contains(htmlRecorder.Body.String(), "rustqs.exe") || strings.Contains(htmlRecorder.Body.String(), updateTestDigest(f.private)) {
		t.Fatalf("html tag body = %s", htmlRecorder.Body.String())
	}

	malformed := f.serve(t, http.MethodGet, "/api/software/releases/tag/not-a-version?channel="+f.channel, nil, nil)
	if malformed.Code != http.StatusBadRequest || strings.Contains(malformed.Body.String(), f.channel) {
		t.Fatalf("malformed version = %d %s, want 400 without the channel", malformed.Code, malformed.Body.String())
	}
	unknown := f.serve(t, http.MethodGet, "/api/software/releases/tag/9.9.9?channel="+f.channel, nil, nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown version status = %d, want 404", unknown.Code)
	}
}

// TestSoftwareUpdateDownloadLocal pins exact bytes, headers, Range, HEAD,
// private/traversal/unknown rejection and no-store.
func TestSoftwareUpdateDownloadLocal(t *testing.T) {
	f := newUpdateFixture(t, false)
	recorder := f.serve(t, http.MethodGet, f.downloadPath("rustqs.exe"), nil, nil)
	if recorder.Code != http.StatusOK || !bytes.Equal(recorder.Body.Bytes(), f.exe) {
		t.Fatalf("download = %d %q, want the exact stored bytes", recorder.Code, recorder.Body.Bytes())
	}
	assertNoStore(t, recorder)
	if got := recorder.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := recorder.Header().Get("Content-Disposition"); got != `attachment; filename="rustqs.exe"` {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := recorder.Header().Get("Content-Length"); got != fmt.Sprint(len(f.exe)) {
		t.Fatalf("Content-Length = %q", got)
	}

	rangeRecorder := f.serve(t, http.MethodGet, f.downloadPath("rustqs.exe"), nil,
		map[string]string{"Range": "bytes=4-7"})
	if rangeRecorder.Code != http.StatusPartialContent || rangeRecorder.Body.String() != string(f.exe[4:8]) {
		t.Fatalf("range = %d %q, want 206 with bytes 4-7", rangeRecorder.Code, rangeRecorder.Body.String())
	}
	if got := rangeRecorder.Header().Get("Content-Range"); got != fmt.Sprintf("bytes 4-7/%d", len(f.exe)) {
		t.Fatalf("Content-Range = %q", got)
	}

	headRecorder := f.serve(t, http.MethodHead, f.downloadPath("rustqs.exe"), nil, nil)
	if headRecorder.Code != http.StatusOK || headRecorder.Body.Len() != 0 {
		t.Fatalf("HEAD = %d with %d body bytes, want 200 and no body", headRecorder.Code, headRecorder.Body.Len())
	}
	if got := headRecorder.Header().Get("Content-Length"); got != fmt.Sprint(len(f.exe)) {
		t.Fatalf("HEAD Content-Length = %q", got)
	}

	custom := f.serve(t, http.MethodGet, f.downloadPath("custom_.txt"), nil, nil)
	wantPublic, err := service.PublicCustomTxt(string(f.private))
	if err != nil {
		t.Fatalf("public custom_.txt: %v", err)
	}
	if custom.Code != http.StatusOK || custom.Body.String() != wantPublic {
		t.Fatalf("custom_.txt download = %d %q, want the transformed content", custom.Code, custom.Body.String())
	}
	assertNoStore(t, custom)
	if strings.Contains(custom.Body.String(), string(f.private)) ||
		strings.Contains(custom.Body.String(), updateTestDigest(f.private)) ||
		strings.Contains(custom.Body.String(), "password-secret") {
		t.Fatalf("custom_.txt download exposed private content: %s", custom.Body.String())
	}
	decodedCustom, err := base64.StdEncoding.DecodeString(custom.Body.String())
	if err != nil {
		t.Fatalf("custom_.txt download is not base64: %v", err)
	}
	if !strings.Contains(string(decodedCustom), "enable-audio") ||
		strings.Contains(string(decodedCustom), "allow-hide-cm") ||
		strings.Contains(string(decodedCustom), "verification-method") {
		t.Fatalf("custom_.txt public content = %s", decodedCustom)
	}

	for _, name := range []string{"missing.exe", "..", ".", "..%2Fstate%2F1%2Fpublished.json"} {
		rejected := f.serve(t, http.MethodGet, f.downloadPath(name), nil, nil)
		if rejected.Code != http.StatusNotFound {
			t.Fatalf("download(%q) status = %d, want 404", name, rejected.Code)
		}
		if strings.Contains(rejected.Body.String(), f.channel) || strings.Contains(rejected.Body.String(), "output/") {
			t.Fatalf("download(%q) error body leaked state: %s", name, rejected.Body.String())
		}
	}
}

// TestSoftwareUpdateTagStoreOutageIs503AndRevokedIs404 pins the error contract:
// an artifact-store outage is operational (503), while a revoked release is a
// plain 404.
func TestSoftwareUpdateTagStoreOutageIs503AndRevokedIs404(t *testing.T) {
	f := newUpdateFixture(t, false)
	previous := service.ArtifactStoreFor
	service.ArtifactStoreFor = func() (artifactstore.Store, error) { return nil, errors.New("store down") }
	t.Cleanup(func() { service.ArtifactStoreFor = previous })

	target := "/api/software/releases/tag/" + updateTestVersion + "?channel=" + f.channel
	outage := f.serve(t, http.MethodGet, target, nil, nil)
	if outage.Code != http.StatusServiceUnavailable {
		t.Fatalf("store outage status = %d, want 503; body=%s", outage.Code, outage.Body.String())
	}
	if strings.Contains(outage.Body.String(), "store down") {
		t.Fatalf("store outage body leaked the cause: %s", outage.Body.String())
	}

	service.ArtifactStoreFor = previous
	if err := f.db.Model(&model.SoftwareRelease{}).Where("channel = ?", f.channel).
		Update("state", model.SoftwareReleaseStateRevoked).Error; err != nil {
		t.Fatalf("revoke release: %v", err)
	}
	revoked := f.serve(t, http.MethodGet, target, nil, nil)
	if revoked.Code != http.StatusNotFound {
		t.Fatalf("revoked status = %d, want 404; body=%s", revoked.Code, revoked.Body.String())
	}
}

// TestSoftwareUpdateDownloadRemoteCustomTxtProxies pins that the derived
// custom_.txt is served from the store on a remote backend rather than
// redirecting to a presigned URL for the private object.
func TestSoftwareUpdateDownloadRemoteCustomTxtProxies(t *testing.T) {
	f := newUpdateFixture(t, true)
	recorder := f.serve(t, http.MethodGet, f.downloadPath("custom_.txt"), nil, nil)
	wantPublic, err := service.PublicCustomTxt(string(f.private))
	if err != nil {
		t.Fatalf("public custom_.txt: %v", err)
	}
	if recorder.Code != http.StatusOK || recorder.Body.String() != wantPublic {
		t.Fatalf("remote custom_.txt = %d %q, want the proxied transformed content", recorder.Code, recorder.Body.String())
	}
	if location := recorder.Header().Get("Location"); location != "" {
		t.Fatalf("remote custom_.txt redirected to %q, want a proxy", location)
	}
	assertNoStore(t, recorder)
}

// TestSoftwareUpdateMalformedPrivateCustomTxtFailsClosed pins that unparseable
// private content is never copied as a raw fallback.
func TestSoftwareUpdateMalformedPrivateCustomTxtFailsClosed(t *testing.T) {
	f := newUpdateFixture(t, false)
	bad := []byte(base64.StdEncoding.EncodeToString([]byte("not-json")))
	key := fmt.Sprintf("output/%d/custom_.txt", f.build.Id)
	if _, err := f.store.Put(context.Background(), key, bytes.NewReader(bad), int64(len(bad))); err != nil {
		t.Fatalf("replace private object: %v", err)
	}
	recorder := f.serve(t, http.MethodGet, f.downloadPath("custom_.txt"), nil, nil)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("malformed custom_.txt status = %d, want 404; body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "not-json") || strings.Contains(recorder.Body.String(), string(bad)) {
		t.Fatalf("malformed custom_.txt response leaked content: %s", recorder.Body.String())
	}
	assertNoStore(t, recorder)
}

// TestSoftwareUpdateDownloadRemote pins the S3 branch: 302 to the short-lived
// signed URL, with the URL never written into the body.
func TestSoftwareUpdateDownloadRemote(t *testing.T) {
	f := newUpdateFixture(t, true)
	recorder := f.serve(t, http.MethodGet, f.downloadPath("rustqs.exe"), nil, nil)
	if recorder.Code != http.StatusFound {
		t.Fatalf("remote download status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	assertNoStore(t, recorder)
	if got := recorder.Header().Get("Location"); got != f.signed {
		t.Fatalf("Location = %q, want the signed URL", got)
	}
	if strings.Contains(recorder.Body.String(), "X-Amz-Signature") {
		t.Fatalf("response body echoed the signed URL: %s", recorder.Body.String())
	}
}
