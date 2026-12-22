package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"rustdesk-server/api/model"
)

const (
	maxPublishedOutputFiles      = 4096
	maxPublishedOutputFileBytes  = uint64(512 << 20)
	maxPublishedOutputTotalBytes = uint64(1 << 30)
)

const publishedOutputPublicationContext = "github-artifact-canonical-output-v2"

var (
	publishedOutputExportMu    sync.Mutex
	publishedOutputEntriesHook = func() {}
)

// WithPublishedOutputExportLock serializes bounded reads of canonical output
// with handoff and archive packaging. Writers outside this process still have
// to be detected by the caller's before/after digest comparison.
func WithPublishedOutputExportLock(operation func() error) error {
	if operation == nil {
		return errors.New("published output export operation is required")
	}
	publishedOutputExportMu.Lock()
	defer publishedOutputExportMu.Unlock()
	return operation()
}

// enumerateOutputFiles validates the canonical flat output directory and
// returns its regular files. It is the listing step shared by the local
// staging validator and the legacy local source.
func enumerateOutputFiles(outputDir string, build *model.CustomBuild) ([]OutputFile, error) {
	if outputDir == "" {
		return nil, errors.New("published output directory is required")
	}
	if build == nil {
		return nil, errors.New("build record is required")
	}
	info, err := os.Lstat(outputDir)
	if err != nil {
		return nil, fmt.Errorf("inspect final artifact output: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("final artifact output is not a regular directory")
	}
	entries, err := os.ReadDir(outputDir)
	if err != nil {
		return nil, fmt.Errorf("read final artifact output: %w", err)
	}
	if len(entries) == 0 {
		return nil, errors.New("final artifact output contains no published files")
	}
	if len(entries) > maxPublishedOutputFiles {
		return nil, fmt.Errorf("final artifact output contains too many files: %d", len(entries))
	}

	appName := build.AppName
	if err := ValidateOutputAppName(appName); err != nil {
		return nil, err
	}
	files := make([]OutputFile, 0, len(entries))
	seenWindowsNames := make(map[string]string)
	foundExecutable := false
	var totalBytes uint64
	for _, entry := range entries {
		if build.Platform == string(PlatformWindows) {
			if err := ValidateWindowsArtifactFilename(entry.Name()); err != nil {
				return nil, fmt.Errorf("invalid published Windows artifact %q: %w", entry.Name(), err)
			}
			nameKey := WindowsArtifactNameKey(entry.Name())
			if previous, exists := seenWindowsNames[nameKey]; exists {
				return nil, fmt.Errorf("published Windows artifact names collide case-insensitively: %q and %q", previous, entry.Name())
			}
			seenWindowsNames[nameKey] = entry.Name()
		}
		entryPath := filepath.Join(outputDir, entry.Name())
		entryInfo, err := os.Lstat(entryPath)
		if err != nil {
			return nil, fmt.Errorf("inspect final artifact %q: %w", entry.Name(), err)
		}
		if entryInfo.IsDir() || entryInfo.Mode()&os.ModeSymlink != 0 || !entryInfo.Mode().IsRegular() {
			return nil, fmt.Errorf("final artifact output contains non-regular entry %q", entry.Name())
		}
		if entryInfo.Size() < 0 || uint64(entryInfo.Size()) > maxPublishedOutputFileBytes {
			return nil, fmt.Errorf("final artifact %q exceeds published output file limit", entry.Name())
		}
		if totalBytes > maxPublishedOutputTotalBytes-uint64(entryInfo.Size()) {
			return nil, errors.New("final artifact output exceeds published aggregate limit")
		}
		totalBytes += uint64(entryInfo.Size())
		relativeName, err := filepath.Rel(outputDir, entryPath)
		if err != nil || relativeName == "." || strings.HasPrefix(relativeName, ".."+string(filepath.Separator)) || relativeName == ".." {
			return nil, fmt.Errorf("invalid published output name %q", entry.Name())
		}
		files = append(files, OutputFile{Name: filepath.ToSlash(relativeName), Size: entryInfo.Size()})
		if strings.EqualFold(entry.Name(), appName+".exe") {
			foundExecutable = true
		}
	}
	if build.Platform == string(PlatformWindows) && !foundExecutable {
		return nil, fmt.Errorf("final artifact output is missing required %s.exe", appName)
	}
	return files, nil
}

// publishedOutputManifest validates the canonical flat output and computes a
// deterministic SHA-256 over the immutable publication identity followed by
// relative names, sizes, and contents in name order. The provider does not
// cryptographically sign this value; binding it here prevents a valid output
// from being reused for another build, run, or artifact.
func publishedOutputManifest(outputDir string, build *model.CustomBuild) (int64, string, error) {
	size, digest, err := publishedOutputManifestCapture(outputDir, build, nil)
	return size, digest, err
}

// publishedOutputManifestCapture is publishedOutputManifest with an optional
// sink for the per-file digests computed during the same read.
func publishedOutputManifestCapture(outputDir string, build *model.CustomBuild, capture *[]OutputFile) (int64, string, error) {
	files, err := enumerateOutputFiles(outputDir, build)
	if err != nil {
		return 0, "", err
	}
	size, digest, hashed, err := publishedOutputDigest(context.Background(), build, files, func(_ context.Context, name string) (io.ReadCloser, int64, error) {
		return openLocalOutputFile(outputDir, name)
	})
	if err != nil {
		return 0, "", err
	}
	if capture != nil {
		*capture = hashed
	}
	return size, digest, nil
}

func writeManifestString(hasher io.Writer, value string) {
	writeManifestUint64(hasher, uint64(len(value)))
	_, _ = io.WriteString(hasher, value)
}

func writeManifestUint64(hasher io.Writer, value uint64) {
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], value)
	_, _ = hasher.Write(encoded[:])
}

func validPublishedDigest(digest string) bool {
	if len(digest) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func publishedDigestMatches(stored, computed string) bool {
	if !validPublishedDigest(stored) || !validPublishedDigest(computed) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(stored)), []byte(strings.ToLower(computed))) == 1
}

// ValidatePublishedOutputDigest revalidates the canonical output and compares
// it with the write-once digest recorded for a completed build.
func ValidatePublishedOutputDigest(build *model.CustomBuild) (int64, error) {
	if build == nil {
		return 0, errors.New("build record is required")
	}
	if build.PublicationRecordedAt <= 0 || !validPublishedDigest(build.PublishedDigest) {
		return 0, errors.New("published output marker or digest is missing")
	}
	if _, err := CompletedBuildProvenanceFromRecord(build); err != nil {
		return 0, err
	}
	size, err := ValidatePublishedOutputProof(build)
	if err != nil {
		return 0, err
	}
	return size, nil
}

// validateStoredProducerManifestIdentity enforces the producer-owned proof for
// provider-backed outputs. Legacy identity-less rows intentionally retain their
// manifest-optional compatibility path; they remain non-public through the
// completed-build provenance predicate. The bool reports whether a manifest is
// required for this row.
func validateStoredProducerManifestIdentity(build *model.CustomBuild) (ProducerManifest, bool, error) {
	if build == nil {
		return ProducerManifest{}, false, errors.New("build record is required")
	}
	if !RequiresProducerManifest(build) {
		return ProducerManifest{}, false, nil
	}
	manifest, err := ProducerManifestFromStoredJSON(build.ProducerManifestJSON)
	if err != nil {
		return ProducerManifest{}, false, fmt.Errorf("provider publication requires a valid stored producer manifest: %w", err)
	}
	if err := ValidateProducerManifestForBuild(manifest, build); err != nil {
		return ProducerManifest{}, false, fmt.Errorf("provider publication manifest does not match immutable build identity: %w", err)
	}
	return manifest, true, nil
}

func validateStoredProducerManifestOutput(build *model.CustomBuild, outputDir string) error {
	manifest, required, err := validateStoredProducerManifestIdentity(build)
	if err != nil || !required {
		return err
	}
	if _, err := ValidateProducerManifestOutput(manifest, outputDir); err != nil {
		return fmt.Errorf("provider publication output does not match stored producer manifest: %w", err)
	}
	return nil
}

// validateProducerManifestMarkerFiles checks a store-only publication against
// the validated producer manifest: public files must match the marker's name,
// size and SHA-256, and the marker must carry exactly the declared private
// filenames in addition to the public set.
func validateProducerManifestMarkerFiles(manifest ProducerManifest, markerFiles []OutputFile) error {
	public := make(map[string]ProducerManifestFile, len(manifest.Files))
	for _, file := range manifest.Files {
		public[file.Name] = file
	}
	private := make(map[string]struct{}, len(manifest.PrivateFilenames))
	for _, name := range manifest.PrivateFilenames {
		private[name] = struct{}{}
	}
	if len(markerFiles) != len(public)+len(private) {
		return fmt.Errorf("publication marker contains %d files, want %d", len(markerFiles), len(public)+len(private))
	}
	seen := make(map[string]struct{}, len(markerFiles))
	for _, file := range markerFiles {
		if _, duplicate := seen[file.Name]; duplicate {
			return fmt.Errorf("publication marker contains duplicate file %q", file.Name)
		}
		seen[file.Name] = struct{}{}
		if declared, ok := public[file.Name]; ok {
			if declared.Size != file.Size {
				return fmt.Errorf("publication marker file %q size does not match the producer manifest", file.Name)
			}
			if !strings.EqualFold(declared.SHA256, file.SHA256) {
				return fmt.Errorf("publication marker file %q digest does not match the producer manifest", file.Name)
			}
			continue
		}
		if _, ok := private[file.Name]; ok {
			continue
		}
		return fmt.Errorf("publication marker contains unexpected file %q", file.Name)
	}
	for name := range public {
		if _, ok := seen[name]; !ok {
			return fmt.Errorf("publication marker is missing producer file %q", name)
		}
	}
	for name := range private {
		if _, ok := seen[name]; !ok {
			return fmt.Errorf("publication marker is missing private file %q", name)
		}
	}
	return nil
}

// ValidatePublishedOutputProof verifies the stored publication marker/digest
// against the current canonical output without requiring the row to be done.
// It is used by recovery and publication code that must not reuse an unproven
// output directory.
func ValidatePublishedOutputProof(build *model.CustomBuild) (int64, error) {
	if build == nil {
		return 0, errors.New("build record is required")
	}
	if build.PublicationRecordedAt <= 0 || !validPublishedDigest(build.PublishedDigest) {
		return 0, errors.New("published output marker or digest is missing")
	}
	// The producer manifest is revalidated against the local staging directory
	// while it exists. A store-only output has no local bytes, so its marker
	// file set is checked against the same validated manifest instead.
	outputDir := BuildOutputDir(build.Id)
	localOutput := false
	if _, statErr := os.Lstat(outputDir); statErr == nil {
		localOutput = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return 0, fmt.Errorf("inspect published output: %w", statErr)
	}
	var manifest ProducerManifest
	manifestRequired := false
	if localOutput {
		if err := validateStoredProducerManifestOutput(build, outputDir); err != nil {
			return 0, err
		}
	} else {
		var err error
		manifest, manifestRequired, err = validateStoredProducerManifestIdentity(build)
		if err != nil {
			return 0, err
		}
	}
	source, err := OutputSourceForBuild(build)
	if err != nil {
		return 0, err
	}
	if !localOutput && manifestRequired {
		files, err := source.Files(context.Background())
		if err != nil {
			return 0, fmt.Errorf("read published output files: %w", err)
		}
		if err := validateProducerManifestMarkerFiles(manifest, files); err != nil {
			return 0, fmt.Errorf("store publication does not match stored producer manifest: %w", err)
		}
	}
	size, digest, _, err := publishedOutputDigestFromSource(context.Background(), build, source)
	if err != nil {
		return 0, err
	}
	if !publishedDigestMatches(build.PublishedDigest, digest) {
		return 0, errors.New("published output digest does not match recorded digest")
	}
	return size, nil
}

// ValidateCompletedPublishedOutput is the shared public readiness predicate.
// Completion, immutable provider identity, stored publication proof, and the
// current output contents must all agree before a completed build is exposed.
func ValidateCompletedPublishedOutput(build *model.CustomBuild) (BuildProvenance, int64, error) {
	if build == nil {
		return BuildProvenance{}, 0, errors.New("build record is required")
	}
	if err := RequireProductionBuildCapability(build.Platform); err != nil {
		return BuildProvenance{}, 0, err
	}
	provenance, err := CompletedBuildProvenanceFromRecord(build)
	if err != nil {
		return BuildProvenance{}, 0, err
	}
	size, err := ValidatePublishedOutputProof(build)
	if err != nil {
		return BuildProvenance{}, 0, err
	}
	return provenance, size, nil
}

// PublishedOutputDigest computes the service-owned digest for a canonical
// output directory. Callers cannot provide an alternate output path.
func PublishedOutputDigest(build *model.CustomBuild) (string, error) {
	if build == nil {
		return "", errors.New("build record is required")
	}
	source, err := OutputSourceForBuild(build)
	if err != nil {
		return "", err
	}
	_, digest, _, err := publishedOutputDigestFromSource(context.Background(), build, source)
	return digest, err
}

// PublishedOutputFileEntries returns deterministic, secret-redacted output
// metadata for an already validated canonical output. custom_.txt is part of
// the service-owned publication digest when present, but its name, size, and
// hash are intentionally omitted from the operator handoff because its bytes
// carry private build settings.
func PublishedOutputFileEntries(build *model.CustomBuild) ([]BuildHandoffOutputFile, error) {
	if build == nil {
		return nil, errors.New("build record is required")
	}
	var files []BuildHandoffOutputFile
	err := WithPublishedOutputExportLock(func() error {
		source, err := OutputSourceForBuild(build)
		if err != nil {
			return err
		}
		if _, _, _, err := publishedOutputDigestFromSource(context.Background(), build, source); err != nil {
			return err
		}
		entries, err := source.Files(context.Background())
		if err != nil {
			return fmt.Errorf("read published output entries: %w", err)
		}
		files = make([]BuildHandoffOutputFile, 0, len(entries))
		for _, entry := range entries {
			if strings.EqualFold(entry.Name, "custom_.txt") {
				continue
			}
			file, _, err := source.Open(context.Background(), entry.Name)
			if err != nil {
				return err
			}
			hasher := sha256.New()
			copied, copyErr := io.Copy(hasher, io.LimitReader(file, int64(maxPublishedOutputFileBytes)+1))
			closeErr := file.Close()
			if copyErr != nil {
				return fmt.Errorf("hash published output entry %q: %w", entry.Name, copyErr)
			}
			if closeErr != nil {
				return fmt.Errorf("close published output entry %q: %w", entry.Name, closeErr)
			}
			if copied != entry.Size {
				return fmt.Errorf("published output entry %q changed during handoff export", entry.Name)
			}
			entryDigest := hex.EncodeToString(hasher.Sum(nil))
			if entry.SHA256 != "" && !strings.EqualFold(entry.SHA256, entryDigest) {
				return fmt.Errorf("published output entry %q changed during handoff export", entry.Name)
			}
			files = append(files, BuildHandoffOutputFile{
				Name:   entry.Name,
				Size:   copied,
				SHA256: entryDigest,
			})
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
		publishedOutputEntriesHook()
		_, digest, _, err := publishedOutputDigestFromSource(context.Background(), build, source)
		if err != nil {
			return fmt.Errorf("recheck published output entries: %w", err)
		}
		if !publishedDigestMatches(build.PublishedDigest, digest) {
			return errors.New("published output changed during handoff export")
		}
		return nil
	})
	return files, err
}

// ValidateRecordedPublishedOutput verifies a write-once publication while a
// build is still active. It is the recovery-only path for failed completion
// persistence and requires exact run/artifact identity.
func (is *CustomBuildService) ValidateRecordedPublishedOutput(buildID uint, expectedRunID, expectedArtifactID int64) (int64, error) {
	if buildID == 0 || expectedRunID <= 0 || expectedArtifactID <= 0 {
		return 0, &BuildProgressPersistenceError{BuildID: buildID, Cause: errors.New("expected build, run, and artifact ids must be positive")}
	}
	var build model.CustomBuild
	if err := DB.Where("id = ? AND status IN ? AND github_run_id = ? AND github_artifact_id = ?", buildID, []string{
		model.CustomBuildStatusBuilding,
		model.CustomBuildStatusDownloading,
		model.CustomBuildStatusExtracting,
	}, expectedRunID, expectedArtifactID).First(&build).Error; err != nil {
		return 0, &BuildProgressPersistenceError{BuildID: buildID, Cause: err}
	}
	provenance, err := BuildProvenanceFromRecord(&build)
	if err != nil {
		return 0, &BuildProgressPersistenceError{BuildID: buildID, Cause: err}
	}
	if provenance.GithubRunID != expectedRunID || provenance.GithubArtifactID != expectedArtifactID {
		return 0, &BuildProgressPersistenceError{BuildID: buildID, Cause: errors.New("published output provenance does not match expected run and artifact")}
	}
	if err := is.requireCompletionCapability(buildID); err != nil {
		return 0, err
	}
	size, err := ValidatePublishedOutputProof(&build)
	if err != nil {
		return 0, &BuildProgressPersistenceError{BuildID: buildID, Cause: err}
	}
	return size, nil
}
