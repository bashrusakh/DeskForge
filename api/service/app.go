package service

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rustdesk-server/api/global"
)

type AppService struct {
}

// defaultResourcesPath matches the packaged configuration default
// (gin.resources-path in api/conf/config.yaml) and the historical relative read.
const defaultResourcesPath = "resources"

// version and commit are populated lazily on the first successful read of
// their resource. versionMu guards both cached values and the read attempts so
// concurrent callers don't race, and so a transient read failure on first call
// (e.g. the /resources volume not mounted yet inside a container) doesn't
// permanently freeze a value at "" - subsequent calls will re-try the read.
// The previous sync.Once-based variant short-circuited every retry into a no-op.
var (
	version   = ""
	commit    = ""
	startTime = ""
	startedAt = time.Now().UTC()
	versionMu sync.Mutex
)

// appResourcesPath is the authoritative location of the API's static
// resources, including the version and beta markers baked into release images.
func appResourcesPath() string {
	if path := global.Config.Gin.ResourcesPath; path != "" {
		return path
	}
	return defaultResourcesPath
}

// readAppResource returns a resource file's whitespace-trimmed content. A
// missing or unreadable file reports ok=false so callers can distinguish it
// from a present but empty value.
func readAppResource(name string) (value string, ok bool) {
	b, err := os.ReadFile(filepath.Join(appResourcesPath(), name))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

func (a *AppService) GetAppVersion() string {
	versionMu.Lock()
	defer versionMu.Unlock()
	if version != "" {
		return version
	}
	v, ok := readAppResource("version")
	if !ok {
		return ""
	}
	version = v
	return version
}

// GetAppCommit returns the short source commit baked into release images, with
// the same resource-path, trimming and retry semantics as GetAppVersion. Local
// source builds have no commit resource and report "".
func (a *AppService) GetAppCommit() string {
	versionMu.Lock()
	defer versionMu.Unlock()
	if commit != "" {
		return commit
	}
	v, ok := readAppResource("commit")
	if !ok {
		return ""
	}
	commit = v
	return commit
}

// IsBeta reports whether this image was built for the beta channel. The marker
// is baked into the image at build time; source runs have no marker and are
// therefore not beta. Only the explicit marker value "1" counts.
func (a *AppService) IsBeta() bool {
	value, ok := readAppResource("beta")
	return ok && value == "1"
}

func init() {
	// Initialize the AppService if needed
	startTime = startedAt.UTC().Format(time.RFC3339)
}

// GetStartTime
func (a *AppService) GetStartTime() string {
	return startTime
}

// Uptime reports how long this API process has been running. A backward clock
// step must not surface as negative uptime.
func (a *AppService) Uptime() time.Duration {
	uptime := time.Since(startedAt)
	if uptime < 0 {
		return 0
	}
	return uptime
}
