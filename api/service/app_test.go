package service

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rustdesk-server/api/global"
)

// useResourcesDir points the service at a temporary resources directory and
// clears the package-level version cache before and after the test.
func useResourcesDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	previous := global.Config
	global.Config.Gin.ResourcesPath = dir
	resetVersionCache()
	t.Cleanup(func() {
		global.Config = previous
		resetVersionCache()
	})
	return dir
}

func resetVersionCache() {
	versionMu.Lock()
	defer versionMu.Unlock()
	version = ""
	commit = ""
}

func TestGetAppVersionUsesResourcesPathAndTrims(t *testing.T) {
	useResourcesDir(t, map[string]string{"version": "  v1.2.3-beta.1\n"})

	if got := (&AppService{}).GetAppVersion(); got != "v1.2.3-beta.1" {
		t.Fatalf("GetAppVersion() = %q, want the trimmed resource value", got)
	}
}

func TestGetAppVersionMissingResourceStaysEmpty(t *testing.T) {
	useResourcesDir(t, map[string]string{"beta": "1"})

	if got := (&AppService{}).GetAppVersion(); got != "" {
		t.Fatalf("GetAppVersion() = %q, want empty when the version resource is absent", got)
	}
}

func TestGetAppVersionWhitespaceOnlyResourceStaysEmpty(t *testing.T) {
	useResourcesDir(t, map[string]string{"version": " \n\t"})

	if got := (&AppService{}).GetAppVersion(); got != "" {
		t.Fatalf("GetAppVersion() = %q, want empty for a whitespace-only resource", got)
	}
}

func TestGetAppVersionDefaultResourcesPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "resources"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "resources", "version"), []byte("v0.0.1"), 0o644); err != nil {
		t.Fatal(err)
	}

	previous := global.Config
	global.Config.Gin.ResourcesPath = ""
	resetVersionCache()
	t.Cleanup(func() {
		global.Config = previous
		resetVersionCache()
	})
	t.Chdir(dir)

	if got := (&AppService{}).GetAppVersion(); got != "v0.0.1" {
		t.Fatalf("GetAppVersion() = %q, want the relative resources/version value", got)
	}
}

func TestGetAppVersionConcurrentCallersShareTheCachedValue(t *testing.T) {
	useResourcesDir(t, map[string]string{"version": "v9.9.9"})

	s := &AppService{}
	wg := sync.WaitGroup{}
	results := make(chan string, 10)
	wg.Add(10)
	for i := 0; i < 10; i++ {
		go func() {
			defer wg.Done()
			results <- s.GetAppVersion()
		}()
	}
	wg.Wait()
	close(results)

	for got := range results {
		if got != "v9.9.9" {
			t.Errorf("concurrent GetAppVersion() = %q, want v9.9.9", got)
		}
	}
}

func TestGetAppCommitUsesResourcesPathAndTrims(t *testing.T) {
	useResourcesDir(t, map[string]string{"commit": "  52391d8\n"})

	if got := (&AppService{}).GetAppCommit(); got != "52391d8" {
		t.Fatalf("GetAppCommit() = %q, want the trimmed resource value", got)
	}
}

func TestGetAppCommitMissingResourceStaysEmpty(t *testing.T) {
	useResourcesDir(t, map[string]string{"version": "v1.0.0"})

	if got := (&AppService{}).GetAppCommit(); got != "" {
		t.Fatalf("GetAppCommit() = %q, want empty when the commit resource is absent", got)
	}
}

func TestIsBetaRequiresTheExplicitMarker(t *testing.T) {
	useResourcesDir(t, map[string]string{"beta": " 1\n"})

	if !(&AppService{}).IsBeta() {
		t.Fatal("IsBeta() = false, want true for marker value 1")
	}
}

func TestIsBetaFalseWithoutMarker(t *testing.T) {
	useResourcesDir(t, map[string]string{"version": "v1.0.0"})

	if (&AppService{}).IsBeta() {
		t.Fatal("IsBeta() = true, want false when no beta marker is present")
	}
}

func TestIsBetaFalseForNonMarkerContent(t *testing.T) {
	for _, content := range []string{"", "0", "false", "true"} {
		useResourcesDir(t, map[string]string{"beta": content})

		if (&AppService{}).IsBeta() {
			t.Fatalf("IsBeta() = true for marker content %q, want false", content)
		}
	}
}

func TestGetStartTimeUsesRFC3339UTC(t *testing.T) {
	got := (&AppService{}).GetStartTime()
	if !strings.HasSuffix(got, "Z") {
		t.Fatalf("GetStartTime() = %q, want RFC3339 UTC", got)
	}
	if _, err := time.Parse(time.RFC3339, got); err != nil {
		t.Fatalf("GetStartTime() = %q: %v", got, err)
	}
}

// A backward clock step must not surface as negative uptime.
func TestUptimeClampsBackwardClock(t *testing.T) {
	previous := startedAt
	t.Cleanup(func() { startedAt = previous })
	startedAt = time.Now().Add(time.Hour)
	if got := (&AppService{}).Uptime(); got != 0 {
		t.Fatalf("Uptime() = %v, want 0 for a start time in the future", got)
	}
}
