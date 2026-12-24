package service

import (
	"encoding/base64"
	"encoding/json"
	"unicode/utf8"
)

// BackupSchemaVersion identifies the manifest and archive layout. A restore
// tool must refuse a version it does not know.
const BackupSchemaVersion = 1

// BackupManifestName is the manifest entry. It is written last, so a truncated
// archive never ends with a complete manifest.
const BackupManifestName = "manifest.json"

// BackupManifest describes one archive without carrying any secret value: the
// environment and configuration files are listed by name, size, digest and
// mode only. ArtifactStorage and ArtifactRoot record the export-time artifact
// backend and local root; both are absent in older archives and ArtifactRoot
// is scratch-only when the backend is s3.
type BackupManifest struct {
	SchemaVersion      int                   `json:"schema_version"`
	AppVersion         string                `json:"app_version"`
	AppCommit          string                `json:"app_commit"`
	CreatedAt          string                `json:"created_at"`
	DatabaseEngine     string                `json:"database_engine"`
	ArtifactStorage    string                `json:"artifact_storage,omitempty"`
	ArtifactRoot       string                `json:"artifact_root,omitempty"`
	Entries            []BackupManifestEntry `json:"entries"`
	IncludedComponents []string              `json:"included_components"`
	Exclusions         []BackupExclusion     `json:"exclusions"`
}

// BackupManifestEntry is one archived entry's identity. Size and SHA-256 cover
// the uncompressed content; Mode is the octal permission string. A name that is
// not valid UTF-8 cannot be represented by a JSON string: it moves to
// NameBase64 and Name is empty, so the manifest stays lossless.
type BackupManifestEntry struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Mode       string `json:"mode"`
	NameBase64 string `json:"name_base64,omitempty"`
}

// BackupExclusion records why a path was not archived. Reason is a fixed
// token. A path that is not valid UTF-8 cannot be represented by a JSON
// string: it moves to PathBase64, so an exclusion never silently loses its
// name.
type BackupExclusion struct {
	Path       string `json:"path"`
	Reason     string `json:"reason"`
	PathBase64 string `json:"path_base64,omitempty"`
}

// newBackupExclusion builds one exclusion without losing a non-UTF-8 name.
func newBackupExclusion(path, reason string) BackupExclusion {
	exclusion := BackupExclusion{Reason: reason}
	if utf8.ValidString(path) {
		exclusion.Path = path
	} else {
		exclusion.PathBase64 = base64.StdEncoding.EncodeToString([]byte(path))
	}
	return exclusion
}

// encode renders the manifest deterministically (struct order, indented).
func (m BackupManifest) encode() ([]byte, error) {
	return json.MarshalIndent(m, "", "  ")
}
