package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/swaggo/swag"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

func TestSwaggerRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Chdir("../..")
	resources := t.TempDir()
	for name, content := range map[string]string{
		"admin/index.html":          "admin SPA",
		"admin/swagger/index.html":  "must not leak through static handler",
		"swagger/index.html":        "Swagger UI",
		"swagger/swagger-ui.css":    "body {}",
		"swagger/oauth2-redirect.js": "oauth",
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

	for _, enabled := range []bool{false, true} {
		global.Config = config.Config{Gin: config.Gin{ResourcesPath: resources}}
		if enabled {
			global.Config.App.ShowSwagger = 1
		}
		engine := gin.New()
		WebInit(engine)
		// Register both real API routers as production does. A conflicting
		// /admin wildcard would panic at registration time.
		Init(engine)
		ApiInit(engine)
		request := func(path string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			return w
		}
		if w := request("/admin/"); w.Code != http.StatusOK || w.Body.String() != "admin SPA" {
			t.Fatalf("admin SPA: %d %q", w.Code, w.Body.String())
		}
		for prefix, instance := range map[string]string{"/swagger": "api", "/admin/swagger": "admin"} {
			for _, name := range []string{"index.html", "doc.json", "swagger-ui.css", "oauth2-redirect.js"} {
				w := request(prefix + "/" + name)
				if !enabled {
					if w.Code != http.StatusNotFound {
						t.Fatalf("disabled %s/%s: %d", prefix, name, w.Code)
					}
					continue
				}
				if w.Code != http.StatusOK || w.Body.Len() == 0 {
					t.Fatalf("%s/%s: %d %s", prefix, name, w.Code, w.Body.String())
				}
				if name == "index.html" && w.Body.String() != "Swagger UI" {
					t.Fatalf("wrong %s UI asset: %q", instance, w.Body.String())
				}
				if name == "doc.json" {
					want, err := swag.ReadDoc(instance)
					if err != nil || !json.Valid(w.Body.Bytes()) || w.Body.String() != want {
						t.Fatalf("wrong %s document: %v", instance, err)
					}
				}
			}
			if w := request(prefix + "/missing.js"); w.Code != http.StatusNotFound {
				t.Fatalf("unknown Swagger asset: %d", w.Code)
			}
			if enabled {
				w := request(prefix + "/")
				if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != prefix+"/index.html" {
					t.Fatalf("Swagger redirect: %d %q", w.Code, w.Header().Get("Location"))
				}
			}
		}
	}
}
