package router

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

func TestWebClientRootRedirectsToVueUI(t *testing.T) {
	t.Setenv("DESKFORGE_DOMAIN", "")
	t.Setenv("DESKFORGE_WS_PROXY", "")
	gin.SetMode(gin.TestMode)

	resources := t.TempDir()
	for name, content := range map[string]string{
		"web/ui/index.html":    "<!doctype html><title>DeskForge Web Client</title>",
		"web/ui/assets/app.js": "console.log('ui')",
		"web/yuv.js":           "// yuv worker",
		"web/libopus.js":       "// opus worker",
	} {
		path := filepath.Join(resources, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	previous := global.Config
	t.Cleanup(func() { global.Config = previous })
	global.Config = config.Config{
		App: config.App{WebClient: 1},
		Gin: config.Gin{ResourcesPath: resources},
	}

	engine := gin.New()
	WebInit(engine)

	for _, path := range []string{"/webclient", "/webclient/"} {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusFound {
			t.Fatalf("GET %s status = %d, want %d", path, recorder.Code, http.StatusFound)
		}
		if location := recorder.Header().Get("Location"); location != "/webclient/ui/" {
			t.Fatalf("GET %s Location = %q, want /webclient/ui/", path, location)
		}
	}

	for _, path := range []string{
		"/webclient/ui/",
		"/webclient/ui/assets/app.js",
		"/webclient/yuv.js",
		"/webclient/libopus.js",
	} {
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want %d", path, recorder.Code, http.StatusOK)
		}
	}
}
