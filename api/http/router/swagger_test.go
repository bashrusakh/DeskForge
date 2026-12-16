package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/swaggo/swag"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

func TestSwaggerRoutes(t *testing.T) {
	// ApiInit loads HTML templates relative to the API working directory.
	t.Chdir("../..")
	gin.SetMode(gin.TestMode)
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })

	for _, route := range []struct {
		name   string
		prefix string
		init   func(*gin.Engine)
	}{
		{name: "api", prefix: "/swagger/", init: ApiInit},
		{name: "admin", prefix: "/admin/swagger/", init: Init},
	} {
		t.Run(route.name, func(t *testing.T) {
			global.Config = config.Config{App: config.App{ShowSwagger: 1}}
			engine := gin.New()
			route.init(engine)

			doc, err := swag.ReadDoc(route.name)
			if err != nil {
				t.Fatal(err)
			}
			for _, asset := range []struct {
				path        string
				contentType string
				contains    string
			}{
				{"index.html", "text/html", "SwaggerUIBundle"},
				{"doc.json", "application/json", ""},
				{"swagger-ui.css", "text/css", ""},
				{"swagger-ui-bundle.js", "application/javascript", ""},
				{"swagger-ui-standalone-preset.js", "application/javascript", ""},
				{"oauth2-redirect.html", "text/html", ""},
				{"favicon-32x32.png", "image/png", ""},
			} {
				w := httptest.NewRecorder()
				engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, route.prefix+asset.path, nil))
				if w.Code != http.StatusOK || w.Body.Len() == 0 {
					t.Fatalf("%s: status = %d, body size = %d", asset.path, w.Code, w.Body.Len())
				}
				if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, asset.contentType) {
					t.Fatalf("%s: Content-Type = %q, want %q", asset.path, got, asset.contentType)
				}
				if asset.contains != "" && !strings.Contains(w.Body.String(), asset.contains) {
					t.Fatalf("%s: missing %q", asset.path, asset.contains)
				}
				if asset.path == "doc.json" && (!json.Valid(w.Body.Bytes()) || w.Body.String() != doc) {
					t.Fatal("wrong Swagger document instance")
				}
			}

			w := httptest.NewRecorder()
			engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, route.prefix+"missing.js", nil))
			if w.Code != http.StatusNotFound {
				t.Fatalf("missing asset: status = %d, want 404", w.Code)
			}

			global.Config.App.ShowSwagger = 0
			disabled := gin.New()
			route.init(disabled)
			for _, path := range []string{"index.html", "doc.json", "swagger-ui.css"} {
				w := httptest.NewRecorder()
				disabled.ServeHTTP(w, httptest.NewRequest(http.MethodGet, route.prefix+path, nil))
				if w.Code != http.StatusNotFound {
					t.Fatalf("disabled %s: status = %d, want 404", path, w.Code)
				}
			}
		})
	}
}
