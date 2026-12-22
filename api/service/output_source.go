package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/artifactstore"
	"rustdesk-server/api/model"
)

const (
	// publishedOutputMarkerSchemaVersion versions the commit marker that makes
	// a stored output set authoritative.
	publishedOutputMarkerSchemaVersion = 1
	// maxPublishedOutputMarkerBytes bounds the marker: at most
	// maxPublishedOutputFiles entries with a flat name and a SHA-256 each.
	maxPublishedOutputMarkerBytes = 4 << 20
	// maxPublishedOutputNameBytes bounds one flat name; filesystem components
	// cannot exceed it and it keeps error text bounded for untrusted markers.
	maxPublishedOutputNameBytes = 255
)

// OutputFile is one canonical published output file. SHA256 is the recorded
// lowercase hex digest when the source knows it; an empty value means the
// caller must hash the content it reads.
type OutputFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// OutputSource is the canonical published output for one build. Files returns
// the exact file set; Open returns one file by its flat name with the size the
// backend reports (or a negative size when unknown).
type OutputSource interface {
	Files(ctx context.Context) ([]OutputFile, error)
	Open(ctx context.Context, name string) (io.ReadCloser, int64, error)
}

// ArtifactStoreFor returns the configured artifact backend. It is a package
// seam, like BuildOutputDir, so tests can substitute a local store.
var ArtifactStoreFor = func() (artifactstore.Store, error) {
	return artifactStore(context.Background(), global.Config.Storage)
}

// ArtifactStoreIsRemote reports whether the configured backend is off-host.
// Callers use it to decide whether canonical output must be promoted into the
// store; a local store already shares the output directory.
var ArtifactStoreIsRemote = func() bool {
	return global.Config.Storage.Type == config.StorageTypeS3
}

// ErrPublishedOutputUnavailable marks a build whose output is neither
// committed in the artifact store nor present in the legacy local directory.
var ErrPublishedOutputUnavailable = fmt.Errorf("published output is unavailable: %w", fs.ErrNotExist)

func artifactOutputPrefix(buildID uint) string {
	return fmt.Sprintf("output/%d", buildID)
}

func artifactStatePrefix(buildID uint) string {
	return fmt.Sprintf("state/%d", buildID)
}

func artifactStagingPrefix(buildID uint) string {
	return fmt.Sprintf("staging/%d", buildID)
}

func publishedOutputMarkerKey(buildID uint) string {
	return artifactStatePrefix(buildID) + "/published.json"
}

// artifactStore builds the backend selected by cfg. An unresolved
// configuration has no authoritative root, so it keeps the store beside the
// effective output root already owned by BuildOutputDir.
func artifactStore(ctx context.Context, cfg config.Storage) (artifactstore.Store, error) {
	if cfg.Type == config.StorageTypeS3 {
		return s3ArtifactStore(ctx, artifactstore.S3Config{
			Endpoint:       cfg.S3.Endpoint,
			Region:         cfg.S3.Region,
			Bucket:         cfg.S3.Bucket,
			Prefix:         cfg.S3.Prefix,
			AccessKey:      cfg.S3.AccessKey,
			SecretKey:      cfg.S3.SecretKey,
			Secure:         cfg.S3.Secure,
			PathStyle:      cfg.S3.PathStyle,
			PublicEndpoint: cfg.S3.PublicEndpoint,
		})
	}
	if cfg.Type != "" && cfg.Type != config.StorageTypeLocal {
		return nil, fmt.Errorf("artifact storage type %q is not supported", cfg.Type)
	}
	root := strings.TrimSpace(cfg.Local.Root)
	switch {
	case root != "":
	case cfg.Type == config.StorageTypeLocal:
		root = config.DefaultStorageLocalRoot
	default:
		root = unresolvedArtifactStoreRoot()
	}
	return localArtifactStore(root)
}

// localArtifactStoreCache keeps the resolved local backend. Configuration is
// fixed at startup, and rebuilding it would sweep staging on every request.
var localArtifactStoreCache struct {
	sync.Mutex
	root  string
	store artifactstore.Store
	set   bool
}

func localArtifactStore(root string) (artifactstore.Store, error) {
	localArtifactStoreCache.Lock()
	defer localArtifactStoreCache.Unlock()
	if localArtifactStoreCache.set && localArtifactStoreCache.root == root {
		return localArtifactStoreCache.store, nil
	}
	store, err := artifactstore.NewLocal(root)
	if err != nil {
		return nil, err
	}
	localArtifactStoreCache.root = root
	localArtifactStoreCache.store = store
	localArtifactStoreCache.set = true
	return store, nil
}

// unresolvedArtifactStoreRoot inverts the effective BuildOutputDir to the root
// that contains output/<id>. BuildOutputDir is the single path owner, so the
// fallback follows whatever effective output root it reports.
func unresolvedArtifactStoreRoot() string {
	dir := filepath.Dir(BuildOutputDir(0))
	if filepath.Base(dir) == "output" {
		return filepath.Dir(dir)
	}
	return dir
}

// artifactStoreSharesOutputRoot reports whether the local artifact store root
// is the directory that owns BuildOutputDir. Promotion into the store is
// skippable only then; any other local root still needs the canonical copy.
func artifactStoreSharesOutputRoot() bool {
	root := strings.TrimSpace(global.Config.Storage.Local.Root)
	if root == "" {
		if global.Config.Storage.Type == config.StorageTypeLocal {
			root = config.DefaultStorageLocalRoot
		} else {
			root = unresolvedArtifactStoreRoot()
		}
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	// unresolvedArtifactStoreRoot inverts the same BuildOutputDir owner to
	// the storage root, rather than its output/<id> directory.
	outputRoot, err := filepath.Abs(unresolvedArtifactStoreRoot())
	if err != nil {
		return false
	}
	return filepath.Clean(rootAbs) == filepath.Clean(outputRoot)
}

// s3ArtifactStore caches the S3 backend because building it loads the AWS
// configuration and can consult the credential chain on every call.
var s3ArtifactStoreCache struct {
	sync.Mutex
	config artifactstore.S3Config
	store  artifactstore.Store
	set    bool
}

// newS3ArtifactStore is the S3 constructor seam used by the cache test.
var newS3ArtifactStore = func(ctx context.Context, cfg artifactstore.S3Config) (artifactstore.Store, error) {
	return artifactstore.NewS3(ctx, cfg)
}

func s3ArtifactStore(ctx context.Context, cfg artifactstore.S3Config) (artifactstore.Store, error) {
	s3ArtifactStoreCache.Lock()
	if s3ArtifactStoreCache.set && s3ArtifactStoreCache.config == cfg {
		store := s3ArtifactStoreCache.store
		s3ArtifactStoreCache.Unlock()
		return store, nil
	}
	s3ArtifactStoreCache.Unlock()

	// The constructor may consult the credential chain, so it runs without
	// the cache mutex; a concurrent caller may build the same client again
	// and the first stored result wins.
	store, err := newS3ArtifactStore(ctx, cfg)
	if err != nil {
		return nil, err
	}

	s3ArtifactStoreCache.Lock()
	defer s3ArtifactStoreCache.Unlock()
	if s3ArtifactStoreCache.set && s3ArtifactStoreCache.config == cfg {
		return s3ArtifactStoreCache.store, nil
	}
	s3ArtifactStoreCache.config = cfg
	s3ArtifactStoreCache.store = store
	s3ArtifactStoreCache.set = true
	return store, nil
}

// isStoreObjectNotFound distinguishes a genuinely absent object from any other
// backend error. Only absence may activate the legacy local read-through.
func isStoreObjectNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	var apiError interface{ ErrorCode() string }
	if errors.As(err, &apiError) {
		switch apiError.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return true
		}
	}
	return false
}

// OutputSourceForBuild resolves the canonical output for build. A valid commit
// marker makes the artifact store authoritative; only an absent marker may fall
// back to the legacy local directory, and any other store error fails closed.
// The marker's digest is not proof by itself: callers must cross-check it
// against the recorded PublishedDigest (ValidatePublishedOutputProof) before
// reuse, and reads re-hash contents against the marker's recorded digests.
func OutputSourceForBuild(build *model.CustomBuild) (OutputSource, error) {
	if build == nil || build.Id == 0 {
		return nil, errors.New("build record is required")
	}
	store, err := ArtifactStoreFor()
	if err != nil {
		return nil, fmt.Errorf("%w: artifact store is unavailable: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	marker, found, err := readPublishedOutputMarker(context.Background(), store, build)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	if found {
		return newStoreOutputSource(store, artifactOutputPrefix(build.Id), marker.Files), nil
	}
	dir := BuildOutputDir(build.Id)
	info, statErr := os.Lstat(dir)
	if statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errors.New("legacy published output is not a regular directory")
		}
		logLegacyOutputReadThrough(build.Id)
		return &localOutputSource{build: build, dir: dir}, nil
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect legacy published output: %w", statErr)
	}
	return nil, fmt.Errorf("build %d: %w", build.Id, ErrPublishedOutputUnavailable)
}

// publishedOutputMarker is the bounded commit record written after every
// canonical file is durably stored. It never lives under output/<id> because
// the digest walks that prefix.
type publishedOutputMarker struct {
	SchemaVersion   int          `json:"schema_version"`
	BuildID         uint         `json:"build_id"`
	Version         string       `json:"version"`
	PublishedDigest string       `json:"published_digest"`
	Files           []OutputFile `json:"files"`
}

func readPublishedOutputMarker(ctx context.Context, store artifactstore.Store, build *model.CustomBuild) (*publishedOutputMarker, bool, error) {
	if store == nil || build == nil || build.Id == 0 {
		return nil, false, errors.New("artifact store and build record are required")
	}
	reader, _, err := store.Open(ctx, publishedOutputMarkerKey(build.Id))
	if err != nil {
		if isStoreObjectNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read publication marker: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(reader, maxPublishedOutputMarkerBytes+1))
	closeErr := reader.Close()
	if readErr != nil {
		return nil, false, fmt.Errorf("read publication marker: %w", readErr)
	}
	if closeErr != nil {
		return nil, false, fmt.Errorf("close publication marker: %w", closeErr)
	}
	if len(data) == 0 || len(data) > maxPublishedOutputMarkerBytes {
		return nil, false, errors.New("publication marker exceeds bounded size")
	}
	if err := rejectDuplicateJSONKeys(data); err != nil {
		return nil, false, fmt.Errorf("publication marker: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var marker publishedOutputMarker
	if err := decoder.Decode(&marker); err != nil {
		return nil, false, fmt.Errorf("decode publication marker: %w", err)
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, false, errors.New("publication marker contains trailing data")
	}
	if err := validatePublishedOutputMarker(&marker, build); err != nil {
		return nil, false, err
	}
	return &marker, true, nil
}

func validatePublishedOutputMarker(marker *publishedOutputMarker, build *model.CustomBuild) error {
	if marker == nil || build == nil {
		return errors.New("publication marker is incomplete")
	}
	if marker.SchemaVersion != publishedOutputMarkerSchemaVersion {
		return fmt.Errorf("publication marker schema version %d is not supported", marker.SchemaVersion)
	}
	if marker.BuildID != build.Id {
		return errors.New("publication marker belongs to another build")
	}
	if marker.Version != build.Version {
		return errors.New("publication marker version does not match the build")
	}
	if !validPublishedDigest(marker.PublishedDigest) {
		return errors.New("publication marker digest is invalid")
	}
	if len(marker.Files) == 0 || len(marker.Files) > maxPublishedOutputFiles {
		return fmt.Errorf("publication marker file count is invalid: %d", len(marker.Files))
	}
	if err := ValidateOutputAppName(build.AppName); err != nil {
		return err
	}
	windowsNames := make(map[string]string)
	var totalBytes uint64
	foundExecutable := false
	previous := ""
	for _, file := range marker.Files {
		if err := validatePublishedOutputName(file.Name); err != nil {
			return err
		}
		if previous != "" && file.Name <= previous {
			return errors.New("publication marker files are not strictly ordered")
		}
		previous = file.Name
		if build.Platform == string(PlatformWindows) {
			if err := ValidateWindowsArtifactFilename(file.Name); err != nil {
				return fmt.Errorf("invalid published Windows artifact %q: %w", file.Name, err)
			}
			nameKey := WindowsArtifactNameKey(file.Name)
			if previousName, exists := windowsNames[nameKey]; exists {
				return fmt.Errorf("published Windows artifact names collide case-insensitively: %q and %q", previousName, file.Name)
			}
			windowsNames[nameKey] = file.Name
		}
		if file.Size < 0 || uint64(file.Size) > maxPublishedOutputFileBytes {
			return fmt.Errorf("final artifact %q exceeds published output file limit", file.Name)
		}
		if totalBytes > maxPublishedOutputTotalBytes-uint64(file.Size) {
			return errors.New("final artifact output exceeds published aggregate limit")
		}
		totalBytes += uint64(file.Size)
		if !validPublishedDigest(file.SHA256) {
			return fmt.Errorf("publication marker file %q digest is invalid", file.Name)
		}
		if strings.EqualFold(file.Name, build.AppName+".exe") {
			foundExecutable = true
		}
	}
	if build.Platform == string(PlatformWindows) && !foundExecutable {
		return fmt.Errorf("final artifact output is missing required %s.exe", build.AppName)
	}
	return nil
}

func validatePublishedOutputName(name string) error {
	if len(name) > maxPublishedOutputNameBytes {
		return fmt.Errorf("published output name exceeds %d bytes", maxPublishedOutputNameBytes)
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.ContainsRune(name, '\x00') {
		return fmt.Errorf("invalid published output name %q", name)
	}
	if filepath.Base(name) != name {
		return fmt.Errorf("published output name %q is not flat", name)
	}
	return nil
}

// localOutputSource serves the legacy on-disk output directory.
type localOutputSource struct {
	build *model.CustomBuild
	dir   string
}

func (s *localOutputSource) Files(ctx context.Context) ([]OutputFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return enumerateOutputFiles(s.dir, s.build)
}

func (s *localOutputSource) Open(_ context.Context, name string) (io.ReadCloser, int64, error) {
	return openLocalOutputFile(s.dir, name)
}

// directoryOutputSource lists a plain directory without build-specific
// canonical checks. It preserves the snapshot helper's historical contract.
type directoryOutputSource struct {
	dir string
}

// NewDirectoryOutputSource adapts a plain directory to OutputSource for
// callers that already own a legacy local path.
func NewDirectoryOutputSource(dir string) OutputSource {
	return &directoryOutputSource{dir: dir}
}

func (s *directoryOutputSource) Files(ctx context.Context) ([]OutputFile, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("read build output directory: %w", err)
	}
	files := make([]OutputFile, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := os.Lstat(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("inspect build artifact %q: %w", entry.Name(), err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("build artifact %q is not a regular file", entry.Name())
		}
		files = append(files, OutputFile{Name: entry.Name(), Size: info.Size()})
	}
	return files, nil
}

func (s *directoryOutputSource) Open(_ context.Context, name string) (io.ReadCloser, int64, error) {
	return openLocalOutputFile(s.dir, name)
}

// storeOutputSource serves a committed object set under one store prefix.
type storeOutputSource struct {
	store  artifactstore.Store
	prefix string
	files  []OutputFile
	byName map[string]OutputFile
}

func newStoreOutputSource(store artifactstore.Store, prefix string, files []OutputFile) *storeOutputSource {
	byName := make(map[string]OutputFile, len(files))
	for _, file := range files {
		byName[file.Name] = file
	}
	return &storeOutputSource{store: store, prefix: prefix, files: append([]OutputFile(nil), files...), byName: byName}
}

func (s *storeOutputSource) Files(ctx context.Context) ([]OutputFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return append([]OutputFile(nil), s.files...), nil
}

func (s *storeOutputSource) Open(ctx context.Context, name string) (io.ReadCloser, int64, error) {
	expected, ok := s.byName[name]
	if !ok {
		return nil, 0, fmt.Errorf("published artifact %q is not in the publication marker", name)
	}
	reader, size, err := s.store.Open(ctx, s.prefix+"/"+name)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: open published artifact %q: %w", errSoftwareReleaseStoreUnavailable, name, err)
	}
	if size >= 0 && size != expected.Size {
		_ = reader.Close()
		return nil, 0, fmt.Errorf("published artifact %q changed during manifest computation", name)
	}
	return reader, size, nil
}

// legacyOutputReadThroughLogged keeps the migration warning to one line per
// build without repeating it for every digest pass.
var legacyOutputReadThroughLogged sync.Map

func logLegacyOutputReadThrough(buildID uint) {
	if _, loaded := legacyOutputReadThroughLogged.LoadOrStore(buildID, struct{}{}); loaded {
		return
	}
	if global.Logger != nil {
		global.Logger.Warn(fmt.Sprintf("custom build %d has no publication marker; reading legacy local output", buildID))
	}
}

// openLocalOutputFile opens one flat file from dir and rejects non-regular
// entries. The canonical name checks belong to the caller.
func openLocalOutputFile(dir, name string) (io.ReadCloser, int64, error) {
	opened, err := os.Open(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return nil, 0, fmt.Errorf("open published artifact %q: %w", name, err)
	}
	info, statErr := opened.Stat()
	if statErr != nil {
		_ = opened.Close()
		return nil, 0, fmt.Errorf("stat published artifact %q: %w", name, statErr)
	}
	if !info.Mode().IsRegular() {
		_ = opened.Close()
		return nil, 0, fmt.Errorf("published artifact %q changed during manifest computation", name)
	}
	return opened, info.Size(), nil
}

// publishedOutputDigest is the single digest algorithm for canonical output.
// It takes an already enumerated file list and an opener, so the local staging
// validator and the source-backed path hash exactly the same byte format:
// publication context, immutable identity strings, then name/size/content in
// name order. It returns the executable size, the digest, and the per-file
// digests it computed while reading.
func publishedOutputDigest(ctx context.Context, build *model.CustomBuild, files []OutputFile, open func(context.Context, string) (io.ReadCloser, int64, error)) (int64, string, []OutputFile, error) {
	if build == nil {
		return 0, "", nil, errors.New("build record is required")
	}
	if open == nil {
		return 0, "", nil, errors.New("published output opener is required")
	}
	if len(files) == 0 {
		return 0, "", nil, errors.New("final artifact output contains no published files")
	}
	if len(files) > maxPublishedOutputFiles {
		return 0, "", nil, fmt.Errorf("final artifact output contains too many files: %d", len(files))
	}
	appName := build.AppName
	if err := ValidateOutputAppName(appName); err != nil {
		return 0, "", nil, err
	}
	sorted := append([]OutputFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var executableSize int64
	foundExecutable := false
	for _, file := range sorted {
		if strings.EqualFold(file.Name, appName+".exe") {
			executableSize = file.Size
			foundExecutable = true
		}
	}
	if build.Platform == string(PlatformWindows) && !foundExecutable {
		return 0, "", nil, fmt.Errorf("final artifact output is missing required %s.exe", appName)
	}

	hasher := sha256.New()
	writeManifestString(hasher, publishedOutputPublicationContext)
	writeManifestUint64(hasher, uint64(build.Id))
	writeManifestUint64(hasher, uint64(build.GithubRunId))
	writeManifestUint64(hasher, uint64(build.GithubArtifactID))
	for _, identity := range []string{
		build.GithubProvider,
		build.GithubRepo,
		build.GithubWorkflow,
		build.WorkflowSelector,
		build.GithubRef,
		build.GithubArtifactName,
		build.GithubRunUrl,
		build.GithubHtmlUrl,
		build.GithubSourceSha,
		build.Platform,
		build.AppName,
		build.Version,
		build.BuildRef,
		build.SourceTag,
		build.AssetsRelease,
		build.AssetsReleaseAssets,
	} {
		writeManifestString(hasher, identity)
	}
	writeManifestUint64(hasher, uint64(build.AssetsReleaseID))
	hashed := make([]OutputFile, 0, len(sorted))
	for _, file := range sorted {
		writeManifestString(hasher, file.Name)
		writeManifestUint64(hasher, uint64(file.Size))
		opened, size, err := open(ctx, file.Name)
		if err != nil {
			return 0, "", nil, err
		}
		if size >= 0 && size != file.Size {
			_ = opened.Close()
			return 0, "", nil, fmt.Errorf("published artifact %q changed during manifest computation", file.Name)
		}
		fileHasher := sha256.New()
		copied, copyErr := io.Copy(io.MultiWriter(hasher, fileHasher), io.LimitReader(opened, file.Size+1))
		closeErr := opened.Close()
		if copyErr != nil {
			return 0, "", nil, fmt.Errorf("read published artifact %q: %w", file.Name, copyErr)
		}
		if closeErr != nil {
			return 0, "", nil, fmt.Errorf("close published artifact %q: %w", file.Name, closeErr)
		}
		if copied != file.Size {
			return 0, "", nil, fmt.Errorf("published artifact %q changed during manifest computation", file.Name)
		}
		fileDigest := hex.EncodeToString(fileHasher.Sum(nil))
		if file.SHA256 != "" && !strings.EqualFold(file.SHA256, fileDigest) {
			return 0, "", nil, fmt.Errorf("published artifact %q content does not match its recorded digest", file.Name)
		}
		hashed = append(hashed, OutputFile{Name: file.Name, Size: copied, SHA256: fileDigest})
	}
	return executableSize, hex.EncodeToString(hasher.Sum(nil)), hashed, nil
}

// softwareReleasePublicationTimeout bounds background publication work that
// has no request context.
const softwareReleasePublicationTimeout = 5 * time.Minute

// removeLocalPublishedOutputAfterRemoteCommit deletes the local canonical
// output once the remote store holds the publication and the row records it.
// A local store owns that directory, so it is kept there.
func removeLocalPublishedOutputAfterRemoteCommit(buildID uint) error {
	if !ArtifactStoreIsRemote() {
		return nil
	}
	if err := os.RemoveAll(BuildOutputDir(buildID)); err != nil {
		return &BuildProgressPersistenceError{BuildID: buildID, Cause: fmt.Errorf("remove local published output: %w", err)}
	}
	return nil
}

// publishPublishedOutput makes the canonical files durable before the
// database marker is written. A matching existing marker is reused; a
// different one is never overwritten.
func publishPublishedOutput(ctx context.Context, build *model.CustomBuild, digest string, files []OutputFile, manifestJSON string) error {
	if build == nil || build.Id == 0 {
		return errors.New("build record is required")
	}
	if !validPublishedDigest(digest) {
		return errors.New("published output digest is invalid")
	}
	if len(files) == 0 {
		return errors.New("published output file list is empty")
	}
	store, err := ArtifactStoreFor()
	if err != nil {
		return fmt.Errorf("%w: artifact store is unavailable: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	existing, found, err := readPublishedOutputMarker(ctx, store, build)
	if err != nil {
		return fmt.Errorf("%w: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	if found {
		if publishedDigestMatches(existing.PublishedDigest, digest) {
			return nil
		}
		return errors.New("artifact store already holds a different publication marker for this build")
	}
	var manifest *ProducerManifest
	if manifestJSON != "" {
		parsed, err := ProducerManifestFromStoredJSON(manifestJSON)
		if err != nil {
			return err
		}
		manifest = &parsed
	}
	stagingPrefix := artifactStagingPrefix(build.Id) + "/" + fmt.Sprintf("%d", time.Now().UnixNano())
	stagingCleaned := false
	defer func() {
		if stagingCleaned {
			return
		}
		_ = store.DeletePrefix(context.Background(), stagingPrefix)
	}()
	if err := uploadOutputDirectory(ctx, store, stagingPrefix, BuildOutputDir(build.Id), files, manifest); err != nil {
		return err
	}
	staged := newStoreOutputSource(store, stagingPrefix, files)
	_, stagedDigest, _, err := publishedOutputDigest(ctx, build, files, staged.Open)
	if err != nil {
		return fmt.Errorf("verify staged publication: %w", err)
	}
	if !publishedDigestMatches(stagedDigest, digest) {
		return errors.New("staged publication digest does not match the published output digest")
	}
	if ArtifactStoreIsRemote() || !artifactStoreSharesOutputRoot() {
		if err := promoteOutputDirectory(ctx, store, stagingPrefix, build.Id, files); err != nil {
			return err
		}
	}
	if err := store.DeletePrefix(ctx, stagingPrefix); err != nil {
		return fmt.Errorf("%w: clean publication staging: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	stagingCleaned = true
	// Recheck immediately before the commit write: a concurrent publication may
	// have committed while this one was uploading.
	if existing, found, err := readPublishedOutputMarker(ctx, store, build); err != nil {
		return fmt.Errorf("%w: %w", errSoftwareReleaseStoreUnavailable, err)
	} else if found {
		if publishedDigestMatches(existing.PublishedDigest, digest) {
			return nil
		}
		return errors.New("artifact store already holds a different publication marker for this build")
	}
	marker := publishedOutputMarker{
		SchemaVersion:   publishedOutputMarkerSchemaVersion,
		BuildID:         build.Id,
		Version:         build.Version,
		PublishedDigest: digest,
		Files:           files,
	}
	encoded, err := json.Marshal(marker)
	if err != nil {
		return fmt.Errorf("encode publication marker: %w", err)
	}
	if len(encoded) == 0 || len(encoded) > maxPublishedOutputMarkerBytes {
		return errors.New("publication marker exceeds bounded size")
	}
	if _, err := store.Put(ctx, publishedOutputMarkerKey(build.Id), bytes.NewReader(encoded), int64(len(encoded))); err != nil {
		return fmt.Errorf("%w: write publication marker: %w", errSoftwareReleaseStoreUnavailable, err)
	}
	return nil
}

// uploadOutputDirectory streams every canonical file into prefix and verifies
// the backend digest against the file digest and, for public files, the
// producer manifest.
func uploadOutputDirectory(ctx context.Context, store artifactstore.Store, prefix, dir string, files []OutputFile, manifest *ProducerManifest) error {
	manifestDigests := make(map[string]string)
	if manifest != nil {
		for _, file := range manifest.Files {
			manifestDigests[file.Name] = file.SHA256
		}
	}
	for _, file := range files {
		input, err := os.Open(filepath.Join(dir, filepath.FromSlash(file.Name)))
		if err != nil {
			return fmt.Errorf("open output %q for upload: %w", file.Name, err)
		}
		digest, putErr := store.Put(ctx, prefix+"/"+file.Name, input, file.Size)
		closeErr := input.Close()
		if putErr != nil {
			return fmt.Errorf("%w: upload output %q: %w", errSoftwareReleaseStoreUnavailable, file.Name, putErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close output %q after upload: %w", file.Name, closeErr)
		}
		if !strings.EqualFold(digest, file.SHA256) {
			return fmt.Errorf("uploaded output %q digest does not match the published digest", file.Name)
		}
		if expected, ok := manifestDigests[file.Name]; ok && !strings.EqualFold(expected, digest) {
			return fmt.Errorf("uploaded output %q digest does not match the producer manifest", file.Name)
		}
	}
	return nil
}

// promoteOutputDirectory copies the verified staging objects to the canonical
// output prefix. The store has no rename, so the bytes are read once more and
// the backend digest is checked again.
func promoteOutputDirectory(ctx context.Context, store artifactstore.Store, stagingPrefix string, buildID uint, files []OutputFile) error {
	for _, file := range files {
		reader, size, err := store.Open(ctx, stagingPrefix+"/"+file.Name)
		if err != nil {
			return fmt.Errorf("%w: open staged output %q: %w", errSoftwareReleaseStoreUnavailable, file.Name, err)
		}
		if size >= 0 && size != file.Size {
			_ = reader.Close()
			return fmt.Errorf("staged output %q changed during promotion", file.Name)
		}
		digest, putErr := store.Put(ctx, artifactOutputPrefix(buildID)+"/"+file.Name, reader, file.Size)
		closeErr := reader.Close()
		if putErr != nil {
			return fmt.Errorf("%w: promote output %q: %w", errSoftwareReleaseStoreUnavailable, file.Name, putErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close staged output %q: %w", file.Name, closeErr)
		}
		if !strings.EqualFold(digest, file.SHA256) {
			return fmt.Errorf("promoted output %q digest does not match the published digest", file.Name)
		}
	}
	return nil
}

// ValidatePublishedOutputSource resolves and validates the canonical output
// for build without requiring a publication marker on the row.
func ValidatePublishedOutputSource(build *model.CustomBuild) (int64, error) {
	source, err := OutputSourceForBuild(build)
	if err != nil {
		return 0, err
	}
	size, _, _, err := publishedOutputDigestFromSource(context.Background(), build, source)
	return size, err
}

// publishedOutputDigestFromSource hashes an already resolved source with the
// same byte format as the local staging validator.
func publishedOutputDigestFromSource(ctx context.Context, build *model.CustomBuild, source OutputSource) (int64, string, []OutputFile, error) {
	if source == nil {
		return 0, "", nil, errors.New("published output source is required")
	}
	files, err := source.Files(ctx)
	if err != nil {
		return 0, "", nil, fmt.Errorf("list published output: %w", err)
	}
	return publishedOutputDigest(ctx, build, files, source.Open)
}
